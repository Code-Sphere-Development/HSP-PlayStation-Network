// Command plugin-psn shows PlayStation Network accounts (and, optionally,
// friends) as devices: online status, current game, platform, trophies. It
// uses the unofficial PSN API; see README.md and plugin/plugin.yaml.
package main

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

const (
	loopEvery      = time.Second
	trophyEvery    = 5 * time.Minute // trophies change rarely
	trophyRetry    = time.Minute
	tokenSkew      = time.Minute // refresh the access token this long before it ends
	maxBackoff     = 10 * time.Minute
	friendParallel = 3
)

// sink is what the handler reports to (the SDK client).
type sink interface {
	UpsertDevice(pluginsdk.Device) error
	RemoveDevice(extID string) error
	StateWithReason(extCapID string, avail pluginsdk.Availability, reason string, reported any) error
	Logf(level, format string, args ...any)
}

// acct is an added PlayStation account with its runtime state.
type acct struct {
	rec         account
	tokMu       sync.Mutex // serializes token refreshes (refresh tokens rotate)
	access      string     // memory only
	accessExp   time.Time
	needLogin   bool // the refresh token was rejected: sign in again
	nameChecked bool
	status      string // unknown, ok, login_required, error
	next        time.Time
	nextTrophy  time.Time
	fails       int
	busy        bool
	warned      bool
	pres        *presence
	tr          *trophies
}

// fentry is a tracked friend (a device), shared by all accounts tracking it.
type fentry struct {
	pres   *presence
	reason string // "" available; otherwise the reason key
}

type handler struct {
	mu       sync.Mutex
	addMu    sync.Mutex // one sign-in at a time
	out      sink
	ctx      context.Context
	locale   string
	cfg      config
	dataDir  string
	accounts map[string]*acct
	friends  map[string]*fentry
	reported map[string]string // device ID -> signature of what was upserted
	names    map[string]string // friend account ID -> online ID (cache)

	// Seams (zero values select the real ones).
	api       *apiClient
	now       func() time.Time
	tickEvery time.Duration
	manual    bool // no loop: tests call tick themselves
}

func main() { pluginsdk.Run("psn", &handler{}) }

func (h *handler) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

func (h *handler) client() *apiClient {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.api == nil {
		h.api = newAPIClient()
	}
	return h.api
}

func (h *handler) Start(ctx context.Context, c *pluginsdk.Client, raw json.RawMessage) error {
	h.mu.Lock()
	h.locale = c.Locale()
	if h.dataDir == "" {
		h.dataDir = os.Getenv(pluginsdk.EnvData)
	}
	h.mu.Unlock()
	return h.start(ctx, c, raw)
}

// start returns at once; the first polls happen in the loop.
func (h *handler) start(ctx context.Context, out sink, raw json.RawMessage) error {
	cfg, err := parseConfig(raw)
	if err != nil {
		out.Logf("warn", "PlayStation Network plugin configuration invalid: %v", err)
		cfg = config{PollSeconds: defaultPollSeconds}
	}
	list, skipped, lerr := store{h.dataDir}.load()
	if lerr != nil {
		out.Logf("warn", "reading the stored accounts failed: %v", lerr)
	}
	if skipped > 0 {
		out.Logf("warn", "%d stored account(s) are invalid and were skipped", skipped)
	}
	h.mu.Lock()
	h.out, h.ctx, h.cfg = out, ctx, cfg
	h.accounts = map[string]*acct{}
	h.friends = map[string]*fentry{}
	h.reported = map[string]string{}
	h.names = map[string]string{}
	now := h.clock()
	for _, r := range list {
		h.accounts[r.AccountID] = &acct{rec: r, status: "unknown", next: now, nextTrophy: now}
	}
	h.reconcile()
	h.mu.Unlock()
	if !h.manual {
		go h.loop(ctx)
	}
	return nil
}

// ConfigChanged applies a new configuration live; an invalid one is rejected.
func (h *handler) ConfigChanged(_ context.Context, raw json.RawMessage) error {
	cfg, err := parseConfig(raw)
	if err != nil {
		return err
	}
	h.mu.Lock()
	h.cfg = cfg
	limit := h.clock().Add(cfg.pollEvery())
	for _, a := range h.accounts {
		if a.next.After(limit) {
			a.next = limit
		}
	}
	h.mu.Unlock()
	return nil
}

// sortedAccounts returns the accounts ordered by account ID. Caller holds h.mu.
func (h *handler) sortedAccounts() []*acct {
	out := make([]*acct, 0, len(h.accounts))
	for _, a := range h.accounts {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].rec.AccountID < out[j].rec.AccountID })
	return out
}

// desiredFriends is every tracked friend by account ID with the name stored by
// the first (lowest ID) account tracking it, and the tracking accounts. A
// friend that is an own account is not repeated. Caller holds h.mu.
func (h *handler) desiredFriends() (names map[string]string, owners map[string][]*acct) {
	names, owners = map[string]string{}, map[string][]*acct{}
	for _, a := range h.sortedAccounts() {
		for _, f := range a.rec.Friends {
			if _, own := h.accounts[f.AccountID]; own {
				continue
			}
			if _, ok := names[f.AccountID]; !ok {
				names[f.AccountID] = f.Name
			}
			owners[f.AccountID] = append(owners[f.AccountID], a)
		}
	}
	return names, owners
}

func deviceID(accountID string) string { return "psn-" + accountID }

// reconcile makes the reported devices match the accounts and tracked
// friends: new and changed devices are upserted (with the known states),
// devices no longer wanted removed. Caller holds h.mu.
func (h *handler) reconcile() {
	type want struct {
		name string
		own  bool
	}
	wanted := map[string]want{}
	for id, a := range h.accounts {
		wanted[deviceID(id)] = want{a.rec.Name, true}
	}
	fnames, _ := h.desiredFriends()
	for id, n := range fnames {
		wanted[deviceID(id)] = want{n, false}
	}
	var gone []string
	for id := range h.reported {
		if _, ok := wanted[id]; !ok {
			gone = append(gone, id)
		}
	}
	sort.Strings(gone)
	for _, id := range gone {
		if err := h.out.RemoveDevice(id); err != nil {
			h.out.Logf("warn", "removing a device failed: %v", err)
		}
		delete(h.reported, id)
	}
	for fid := range h.friends {
		if _, ok := fnames[fid]; !ok {
			delete(h.friends, fid)
		}
	}
	ids := make([]string, 0, len(wanted))
	for id := range wanted {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		w := wanted[id]
		sig := w.name + "|" + normalizeLocale(h.locale)
		if h.reported[id] == sig {
			continue
		}
		if err := h.out.UpsertDevice(h.device(id, w.name, w.own)); err != nil {
			h.out.Logf("warn", "reporting a device failed: %v", err)
			continue
		}
		h.reported[id] = sig
		accID := strings.TrimPrefix(id, "psn-")
		if w.own {
			h.emitOwn(h.accounts[accID])
		} else {
			if h.friends[accID] == nil {
				h.friends[accID] = &fentry{}
			}
			h.emitFriend(accID, h.friends[accID])
		}
	}
}

// Capability keys.
const (
	keyOnline     = "online"
	keyGame       = "game"
	keyPlatform   = "platform"
	keyLastOnline = "last_online"
	keyLevel      = "trophy_level"
	keyProgress   = "trophy_progress"
	keyBronze     = "trophies_bronze"
	keySilver     = "trophies_silver"
	keyGold       = "trophies_gold"
	keyPlatinum   = "trophies_platinum"
)

var presenceKeys = []string{keyOnline, keyGame, keyPlatform, keyLastOnline}
var trophyKeys = []string{keyLevel, keyProgress, keyBronze, keySilver, keyGold, keyPlatinum}

func (h *handler) device(id, name string, own bool) pluginsdk.Device {
	loc := h.locale
	c := func(key, typ string) pluginsdk.Capability {
		return pluginsdk.Capability{ExternalID: id + "/" + key, Key: key, Name: text(loc, key), Type: typ}
	}
	online := c(keyOnline, pluginsdk.TypeBinarySensor)
	online.DisplayHint = "presence" // present/absent instead of the default text
	game := c(keyGame, pluginsdk.TypeSensor)
	game.Attributes = map[string]any{"value_labels": map[string]string{"": text(loc, "no_game")}}
	last := c(keyLastOnline, pluginsdk.TypeSensor)
	last.DisplayHint = "timestamp"
	caps := []pluginsdk.Capability{online, game, c(keyPlatform, pluginsdk.TypeSensor), last}
	model := text(loc, "model_friend")
	if own {
		model = text(loc, "model_own")
		level := c(keyLevel, pluginsdk.TypeSensor)
		progress := c(keyProgress, pluginsdk.TypeSensor)
		progress.Attributes = map[string]any{"unit": "%"}
		caps = append(caps, level, progress)
		for _, k := range []string{keyBronze, keySilver, keyGold, keyPlatinum} {
			cp := c(k, pluginsdk.TypeSensor)
			cp.Attributes = map[string]any{"state_class": "total_increasing"}
			caps = append(caps, cp)
		}
	}
	return pluginsdk.Device{
		ExternalID: id, Name: name, Manufacturer: "Sony", Model: model,
		Identifiers:  []pluginsdk.Identifier{{Kind: "serial", Value: strings.TrimPrefix(id, "psn-")}},
		Capabilities: caps,
	}
}

func (h *handler) state(id, key string, avail pluginsdk.Availability, reason string, v any) {
	_ = h.out.StateWithReason(id+"/"+key, avail, reason, v)
}

func (h *handler) emitPresence(id string, p presence) {
	h.state(id, keyOnline, pluginsdk.Available, "", map[string]any{"on": p.Online})
	h.state(id, keyGame, pluginsdk.Available, "", map[string]any{"value": p.Game})
	h.state(id, keyPlatform, pluginsdk.Available, "", map[string]any{"value": p.Platform})
	if p.LastOnline.IsZero() {
		h.state(id, keyLastOnline, pluginsdk.Unknown, "", nil)
	} else {
		h.state(id, keyLastOnline, pluginsdk.Available, "", map[string]any{"value": p.LastOnline.Format(time.RFC3339)})
	}
}

func (h *handler) emitTrophies(id string, t trophies) {
	vals := map[string]int{keyLevel: t.Level, keyProgress: t.Progress, keyBronze: t.Bronze, keySilver: t.Silver,
		keyGold: t.Gold, keyPlatinum: t.Platinum}
	for k, v := range vals {
		h.state(id, k, pluginsdk.Available, "", map[string]any{"value": v})
	}
}

func (h *handler) emitAll(id string, keys []string, avail pluginsdk.Availability, reason string) {
	for _, k := range keys {
		h.state(id, k, avail, reason, nil)
	}
}

// emitOwn reports what is known about an own account. Caller holds h.mu.
func (h *handler) emitOwn(a *acct) {
	if a == nil {
		return
	}
	id := deviceID(a.rec.AccountID)
	all := append(append([]string{}, presenceKeys...), trophyKeys...)
	switch {
	case a.needLogin:
		h.emitAll(id, all, pluginsdk.Unavailable, text(h.locale, "reason_login"))
		return
	case a.status == "error":
		h.emitAll(id, all, pluginsdk.Unavailable, pluginsdk.ReasonNoResponse)
		return
	}
	if a.pres != nil {
		h.emitPresence(id, *a.pres)
	} else {
		h.emitAll(id, presenceKeys, pluginsdk.Unknown, "")
	}
	if a.tr != nil {
		h.emitTrophies(id, *a.tr)
	} else {
		h.emitAll(id, trophyKeys, pluginsdk.Unknown, "")
	}
}

// emitFriend reports a tracked friend. Caller holds h.mu.
func (h *handler) emitFriend(fid string, f *fentry) {
	id := deviceID(fid)
	switch {
	case f.reason == "reason_login":
		h.emitAll(id, presenceKeys, pluginsdk.Unavailable, text(h.locale, "reason_login"))
	case f.reason == "reason_private":
		h.emitAll(id, presenceKeys, pluginsdk.Unavailable, text(h.locale, "reason_private"))
	case f.reason == "no_response":
		h.emitAll(id, presenceKeys, pluginsdk.Unavailable, pluginsdk.ReasonNoResponse)
	case f.pres != nil:
		h.emitPresence(id, *f.pres)
	default:
		h.emitAll(id, presenceKeys, pluginsdk.Unknown, "")
	}
}

// loop polls due accounts until ctx ends.
func (h *handler) loop(ctx context.Context) {
	every := h.tickEvery
	if every == 0 {
		every = loopEvery
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.tick(ctx)
		}
	}
}

// tick polls every account whose time has come and returns when all polls
// are done.
func (h *handler) tick(ctx context.Context) {
	h.mu.Lock()
	now := h.clock()
	var due []*acct
	for _, a := range h.sortedAccounts() {
		if !a.busy && !a.needLogin && !now.Before(a.next) {
			a.busy = true
			due = append(due, a)
		}
	}
	h.mu.Unlock()
	var wg sync.WaitGroup
	for _, a := range due {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.poll(ctx, a)
			h.mu.Lock()
			a.busy = false
			h.mu.Unlock()
		}()
	}
	wg.Wait()
}

// withToken calls fn with a valid access token; if Sony answers 401, the
// token is renewed once and fn runs again.
func (h *handler) withToken(ctx context.Context, a *acct, fn func(access string) error) error {
	access, err := h.accessToken(ctx, a, false)
	if err != nil {
		return err
	}
	err = fn(access)
	if isKind(err, kindAuth) {
		if access, err = h.accessToken(ctx, a, true); err != nil {
			return err
		}
		err = fn(access)
	}
	return err
}

// accessToken returns the access token of a, renewing it with the refresh
// token when it is (nearly) expired or force is set. A new refresh token from
// Sony replaces the stored one at once.
func (h *handler) accessToken(ctx context.Context, a *acct, force bool) (string, error) {
	a.tokMu.Lock()
	defer a.tokMu.Unlock()
	h.mu.Lock()
	now := h.clock()
	access, refresh, need := a.access, a.rec.RefreshToken, a.needLogin
	fresh := access != "" && now.Add(tokenSkew).Before(a.accessExp) && !force
	h.mu.Unlock()
	if need {
		return "", &apiError{Kind: kindAuth, Msg: "sign-in expired"}
	}
	if fresh {
		return access, nil
	}
	ts, err := h.client().refresh(ctx, refresh, now)
	if err != nil {
		if isKind(err, kindAuth) {
			h.markNeedLogin(a)
		}
		return "", err
	}
	h.mu.Lock()
	a.access, a.accessExp = ts.Access, ts.AccessExpires
	if ts.Refresh != "" && ts.Refresh != a.rec.RefreshToken {
		a.rec.RefreshToken, a.rec.RefreshExpires = ts.Refresh, ts.RefreshExpires
		if err := h.persistLocked(); err != nil {
			h.out.Logf("warn", "saving the renewed sign-in failed: %v", err)
		}
	}
	h.mu.Unlock()
	return ts.Access, nil
}

// persistLocked writes all accounts. Caller holds h.mu.
func (h *handler) persistLocked() error {
	list := make([]account, 0, len(h.accounts))
	for _, a := range h.sortedAccounts() {
		list = append(list, a.rec)
	}
	return store{h.dataDir}.save(list)
}

// markNeedLogin records that the refresh token was rejected.
func (h *handler) markNeedLogin(a *acct) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if a.needLogin {
		return
	}
	a.needLogin, a.status, a.access = true, "login_required", ""
	h.out.Logf("warn", "the sign-in of account %q expired: add the account again via \"Add device\"", a.rec.Name)
	h.emitOwn(a)
	// Friends nobody else can poll become unavailable.
	_, owners := h.desiredFriends()
	for fid, f := range h.friends {
		if h.pollerOf(owners[fid]) == nil && f.reason != "reason_login" {
			f.reason = "reason_login"
			h.emitFriend(fid, f)
		}
	}
}

// pollerOf is the first account of owners that can still sign in.
func (h *handler) pollerOf(owners []*acct) *acct {
	for _, o := range owners {
		if !o.needLogin {
			return o
		}
	}
	return nil
}

func backoff(every time.Duration, fails int) time.Duration {
	d := every
	for i := 1; i < fails; i++ {
		d *= 2
		if d >= maxBackoff {
			return max(every, maxBackoff)
		}
	}
	return d
}

// poll fetches presence (and now and then trophies) of one account and of
// the friends it is responsible for, and reports changes.
func (h *handler) poll(ctx context.Context, a *acct) {
	id := a.rec.AccountID
	var pres presence
	err := h.withToken(ctx, a, func(access string) (err error) {
		pres, err = h.client().presence(ctx, access, id)
		return err
	})
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		h.pollFailed(a, err)
		return
	}
	h.mu.Lock()
	a.pres = &pres
	recovered := a.warned || a.status == "error"
	a.status, a.fails, a.warned = "ok", 0, false
	a.next = h.clock().Add(h.cfg.pollEvery())
	if recovered {
		h.out.Logf("info", "account %q reachable again", a.rec.Name)
	}
	h.emitOwn(a)
	needTrophies := !h.clock().Before(a.nextTrophy)
	needName := !a.nameChecked
	h.mu.Unlock()

	if needTrophies {
		var tr trophies
		terr := h.withToken(ctx, a, func(access string) (err error) {
			tr, err = h.client().trophySummary(ctx, access)
			return err
		})
		h.mu.Lock()
		if terr == nil {
			a.tr, a.nextTrophy = &tr, h.clock().Add(trophyEvery)
			h.emitOwn(a)
		} else {
			a.nextTrophy = h.clock().Add(trophyRetry)
		}
		h.mu.Unlock()
	}
	if needName {
		var name string
		nerr := h.withToken(ctx, a, func(access string) (err error) {
			name, err = h.client().onlineID(ctx, access, "me")
			return err
		})
		if n, ok := cleanName(name); nerr == nil && ok && n != "" {
			h.mu.Lock()
			a.nameChecked = true
			if n != a.rec.Name {
				a.rec.Name = n
				if err := h.persistLocked(); err != nil {
					h.out.Logf("warn", "saving the account name failed: %v", err)
				}
				h.reconcile()
			}
			h.mu.Unlock()
		}
	}
	h.pollFriends(ctx, a)
}

// pollFailed handles a failed poll of an own account.
func (h *handler) pollFailed(a *acct, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if a.needLogin {
		return // markNeedLogin did the reporting
	}
	every := h.cfg.pollEvery()
	now := h.clock()
	if e, ok := err.(*apiError); ok && e.Kind == kindRate {
		wait := e.RetryAfter
		if wait < every {
			wait = every
		}
		a.next = now.Add(wait)
		if !a.warned {
			a.warned = true
			h.out.Logf("warn", "the PlayStation Network asks for fewer requests, pausing account %q for %s", a.rec.Name, wait.Round(time.Second))
		}
		return // keep the last states
	}
	a.fails++
	a.next = now.Add(backoff(every, a.fails))
	if a.status != "error" {
		a.status, a.warned = "error", true
		h.out.Logf("warn", "the PlayStation Network is not reachable for account %q: %v", a.rec.Name, err)
		h.emitOwn(a)
	}
}

// pollFriends polls the friends whose first usable account is a.
func (h *handler) pollFriends(ctx context.Context, a *acct) {
	h.mu.Lock()
	_, owners := h.desiredFriends()
	var mine []string
	for fid, ow := range owners {
		if h.pollerOf(ow) == a {
			mine = append(mine, fid)
		}
	}
	h.mu.Unlock()
	sort.Strings(mine)
	type result struct {
		p   presence
		err error
	}
	results := make([]result, len(mine))
	sem := make(chan struct{}, friendParallel)
	var wg sync.WaitGroup
	for i, fid := range mine {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			results[i].err = h.withToken(ctx, a, func(access string) (err error) {
				results[i].p, err = h.client().presence(ctx, access, fid)
				return err
			})
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, fid := range mine {
		f := h.friends[fid]
		if f == nil {
			continue // removed meanwhile
		}
		r := results[i]
		reason := ""
		switch {
		case r.err == nil:
			p := r.p
			f.pres = &p
		case isKind(r.err, kindRate):
			wait := defaultRetryAfter
			if e, ok := r.err.(*apiError); ok && e.RetryAfter > 0 {
				wait = e.RetryAfter
			}
			if until := h.clock().Add(wait); until.After(a.next) {
				a.next = until
			}
			continue // keep the last state
		case isKind(r.err, kindForbidden), isKind(r.err, kindNotFound):
			reason = "reason_private"
		case isKind(r.err, kindAuth):
			reason = "reason_login"
		default:
			reason = "no_response"
		}
		if reason != f.reason {
			if reason != "" {
				h.out.Logf("warn", "the status of a tracked friend cannot be read (%s)", reason)
			}
			f.reason = reason
		}
		h.emitFriend(fid, f)
	}
}

// Command: the plugin has only sensors.
func (h *handler) Command(context.Context, string, string, map[string]any) error {
	return pluginsdk.Errorf("unsupported", "the PlayStation Network plugin has no commands")
}

func (h *handler) Snapshot(context.Context, string) ([]byte, string, error) {
	return nil, "", pluginsdk.Errorf("unsupported", "the PlayStation Network plugin has no snapshots")
}
