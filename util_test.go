package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

// --- fake sink ---------------------------------------------------------------

type stateRec struct {
	avail    pluginsdk.Availability
	reason   string
	reported map[string]any
}

type fakeSink struct {
	mu      sync.Mutex
	devices map[string]pluginsdk.Device
	upserts int
	removed []string
	states  map[string]stateRec
	logs    []string // "level: message"
}

func newSink() *fakeSink {
	return &fakeSink{devices: map[string]pluginsdk.Device{}, states: map[string]stateRec{}}
}

func (s *fakeSink) UpsertDevice(d pluginsdk.Device) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.devices[d.ExternalID] = d
	s.upserts++
	return nil
}

func (s *fakeSink) RemoveDevice(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.devices, id)
	s.removed = append(s.removed, id)
	return nil
}

func (s *fakeSink) StateWithReason(id string, avail pluginsdk.Availability, reason string, reported any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := stateRec{avail: avail, reason: reason}
	if reported != nil {
		b, _ := json.Marshal(reported)
		_ = json.Unmarshal(b, &rec.reported)
	}
	s.states[id] = rec
	return nil
}

func (s *fakeSink) Logf(level, format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs = append(s.logs, level+": "+fmt.Sprintf(format, args...))
}

func (s *fakeSink) state(id string) stateRec {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.states[id]
}

func (s *fakeSink) count(level string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, l := range s.logs {
		if strings.HasPrefix(l, level+": ") {
			n++
		}
	}
	return n
}

func (s *fakeSink) allLogs() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.logs, "\n")
}

// --- fake PlayStation Network -------------------------------------------------

type fakePSN struct {
	mu  sync.Mutex
	srv *httptest.Server

	npsso     string
	accountID string
	onlineID  string

	nAccess, nRefresh int
	access            map[string]bool // valid access tokens
	refresh           map[string]bool // valid refresh tokens
	tokenStatus       int             // forced status of the token endpoint, 0: normal
	rotate            bool            // a refresh answer carries a new refresh token

	presence map[string]string // account ID -> JSON of basicPresence (default: offline)
	presCode map[string]int    // account ID -> forced status
	friends  []string
	names    map[string]string // account ID -> online ID
	trophy   string
	apiCode  int // forced status for every API call, 0: normal
	profCode int // forced status for the profile of anyone but "me"
	retry    string

	hits         map[string]int
	sawBasic     bool
	sawRedirect  bool
	authedAPIAll bool
}

func newFakePSN(t *testing.T) *fakePSN {
	t.Helper()
	f := &fakePSN{
		npsso: "N" + strings.Repeat("a1B2", 15) + "z", accountID: "1111111111111111111", onlineID: "Collin_PSN",
		access: map[string]bool{}, refresh: map[string]bool{}, rotate: true,
		presence: map[string]string{}, presCode: map[string]int{}, names: map[string]string{}, hits: map[string]int{},
		trophy: `{"accountId":"1111111111111111111","trophyLevel":"312","progress":47,"tier":4,"earnedTrophies":{"bronze":900,"silver":300,"gold":120,"platinum":25}}`,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/auth/authorize", f.authorize)
	mux.HandleFunc("/auth/token", f.token)
	mux.HandleFunc("/redirected", func(http.ResponseWriter, *http.Request) {
		f.mu.Lock()
		f.sawRedirect = true
		f.mu.Unlock()
	})
	mux.HandleFunc("/api/", f.api)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakePSN) client() *apiClient {
	c := newAPIClient()
	c.authBase = f.srv.URL + "/auth"
	c.apiBase = f.srv.URL + "/api"
	return c
}

func (f *fakePSN) hit(k string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[k]
}

func (f *fakePSN) authorize(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hits["authorize"]++
	if r.Header.Get("Cookie") == "npsso="+f.npsso {
		w.Header().Set("Location", "com.scee.psxandroid.scecompcall://redirect/?code=v3.CODE&cid=abc")
	} else {
		w.Header().Set("Location", "com.scee.psxandroid.scecompcall://redirect/?error=login_required&error_description=x")
	}
	w.WriteHeader(http.StatusFound)
}

func (f *fakePSN) newTokens(w http.ResponseWriter) {
	f.nAccess++
	acc := fmt.Sprintf("ACCESS-%d", f.nAccess)
	f.access[acc] = true
	out := map[string]any{"access_token": acc, "expires_in": 3600, "token_type": "bearer"}
	if f.rotate {
		f.nRefresh++
		ref := fmt.Sprintf("REFRESH-%d", f.nRefresh)
		f.refresh[ref] = true
		out["refresh_token"], out["refresh_token_expires_in"] = ref, 5183999
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (f *fakePSN) token(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hits["token"]++
	if strings.HasPrefix(r.Header.Get("Authorization"), "Basic ") {
		f.sawBasic = true
	}
	if r.Method != http.MethodPost || r.ParseForm() != nil {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if f.tokenStatus != 0 {
		if f.retry != "" {
			w.Header().Set("Retry-After", f.retry)
		}
		w.WriteHeader(f.tokenStatus)
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		f.hits["token-code"]++
		if r.PostForm.Get("code") != "v3.CODE" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.nRefresh++
		f.nAccess++
		acc, ref := fmt.Sprintf("ACCESS-%d", f.nAccess), fmt.Sprintf("REFRESH-%d", f.nRefresh)
		f.access[acc], f.refresh[ref] = true, true
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": acc, "expires_in": 3600, "refresh_token": ref, "refresh_token_expires_in": 5183999})
	case "refresh_token":
		f.hits["token-refresh"]++
		old := r.PostForm.Get("refresh_token")
		if !f.refresh[old] {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		if f.rotate {
			delete(f.refresh, old)
		}
		f.newTokens(w)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (f *fakePSN) api(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hits["api"]++
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !f.access[tok] {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if f.apiCode != 0 {
		if f.retry != "" {
			w.Header().Set("Retry-After", f.retry)
		}
		w.WriteHeader(f.apiCode)
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/api")
	switch {
	case p == "/trophy/v1/users/me/trophySummary":
		f.hits["trophies"]++
		_, _ = w.Write([]byte(f.trophy))
	case strings.HasSuffix(p, "/friends"):
		f.hits["friends"]++
		limit, offset := atoiDefault(r.URL.Query().Get("limit"), 10), atoiDefault(r.URL.Query().Get("offset"), 0)
		end := min(offset+limit, len(f.friends))
		if offset > end {
			offset = end
		}
		out := map[string]any{"friends": f.friends[offset:end], "totalItemCount": len(f.friends)}
		if end < len(f.friends) {
			out["nextOffset"] = end
		}
		_ = json.NewEncoder(w).Encode(out)
	case strings.HasSuffix(p, "/profiles"):
		f.hits["profiles"]++
		id := strings.Split(strings.TrimPrefix(p, "/userProfile/v1/internal/users/"), "/")[0]
		if id == "me" {
			_, _ = fmt.Fprintf(w, `{"onlineId":%q,"isMe":true}`, f.onlineID)
			return
		}
		if f.profCode != 0 {
			w.WriteHeader(f.profCode)
			return
		}
		n, ok := f.names[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = fmt.Fprintf(w, `{"onlineId":%q}`, n)
	case strings.HasSuffix(p, "/basicPresences"):
		f.hits["presence"]++
		id := strings.Split(strings.TrimPrefix(p, "/userProfile/v1/internal/users/"), "/")[0]
		f.hits["presence-"+id]++
		if code := f.presCode[id]; code != 0 {
			w.WriteHeader(code)
			return
		}
		if b, ok := f.presence[id]; ok {
			_, _ = fmt.Fprintf(w, `{"basicPresence":%s}`, b)
			return
		}
		_, _ = w.Write([]byte(offlinePresence))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

const offlineInner = `{"availability":"unavailable","primaryPlatformInfo":{"onlineStatus":"offline","platform":"PS5","lastOnlineDate":"2026-11-30T20:15:00.000Z"}}`

const offlinePresence = `{"basicPresence":` + offlineInner + `}`

const onlinePresence = `{"availability":"availableToPlay","primaryPlatformInfo":{"onlineStatus":"online","platform":"PS5","lastOnlineDate":"2026-12-01T10:00:00.000Z"},"gameTitleInfoList":[{"npTitleId":"PPSA01","titleName":"Astro Bot","format":"PS5","launchPlatform":"PS5"}]}`

func atoiDefault(s string, d int) int {
	var n int
	if _, err := fmt.Sscanf(s, "%d", &n); err != nil {
		return d
	}
	return n
}

// --- rig ----------------------------------------------------------------------

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type rig struct {
	t   *testing.T
	f   *fakePSN
	out *fakeSink
	h   *handler
	clk *clock
	ctx context.Context
	dir string
}

func newRig(t *testing.T, locale string) *rig {
	t.Helper()
	f := newFakePSN(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r := &rig{t: t, f: f, out: newSink(), ctx: ctx, dir: t.TempDir(),
		clk: &clock{t: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}}
	r.h = &handler{locale: locale, dataDir: r.dir, api: f.client(), now: r.clk.now, manual: true}
	if err := r.h.start(ctx, r.out, nil); err != nil {
		t.Fatal(err)
	}
	return r
}

// restart builds a new handler on the same data directory (a plugin restart).
func (r *rig) restart() {
	r.t.Helper()
	r.out = newSink()
	r.h = &handler{locale: r.h.locale, dataDir: r.dir, api: r.f.client(), now: r.clk.now, manual: true}
	if err := r.h.start(r.ctx, r.out, nil); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) action(name string, payload any) (map[string]any, error) {
	r.t.Helper()
	b, _ := json.Marshal(payload)
	raw, err := r.h.Action(r.ctx, name, b)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		r.t.Fatalf("answer %s: %v", raw, err)
	}
	return out, nil
}

func (r *rig) mustAction(name string, payload any) map[string]any {
	r.t.Helper()
	out, err := r.action(name, payload)
	if err != nil {
		r.t.Fatalf("action %s: %v", name, err)
	}
	return out
}

func (r *rig) addOwn() {
	r.t.Helper()
	r.mustAction("add", map[string]string{"npsso": r.f.npsso})
}

func (r *rig) tick() { r.h.tick(r.ctx) }

// round advances past the polling interval and polls.
func (r *rig) round() {
	r.clk.advance(r.h.cfg.pollEvery() + time.Second)
	r.tick()
}

func errCodeOf(err error) string {
	if e, ok := err.(*pluginsdk.Error); ok {
		return e.Code
	}
	return ""
}

func mustParseURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
