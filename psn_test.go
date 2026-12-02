package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNormalizeNPSSO(t *testing.T) {
	good := strings.Repeat("aB3dEf9h", 8)
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{good, good, true},
		{"  " + good + "\n", good, true},
		{`"` + good + `"`, good, true},
		{`{"npsso":"` + good + `"}`, good, true},
		{"{\n  \"npsso\": \"" + good + "\"\n}", good, true},
		{"", "", false},
		{"short", "", false},
		{good + ";evil=1", "", false},
		{"abc def " + good, "", false},
		{`{"npsso":`, "", false},
		{`{"other":"x"}`, "", false},
		{strings.Repeat("a", 129), "", false},
		{"Cookie: npsso=" + good, "", false},
	} {
		got, ok := normalizeNPSSO(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("normalizeNPSSO(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestExchangeNPSSOSendsCookieAndParsesCode(t *testing.T) {
	f := newFakePSN(t)
	code, err := f.client().exchangeNPSSO(context.Background(), f.npsso)
	if err != nil || code != "v3.CODE" {
		t.Fatalf("code %q, err %v", code, err)
	}
}

func TestExchangeNPSSORejected(t *testing.T) {
	f := newFakePSN(t)
	_, err := f.client().exchangeNPSSO(context.Background(), strings.Repeat("x", 64))
	if !isKind(err, kindAuth) {
		t.Fatalf("want auth error, got %v", err)
	}
	if strings.Contains(err.Error(), strings.Repeat("x", 64)) {
		t.Error("error contains the NPSSO value")
	}
}

func TestExchangeNPSSODoesNotFollowRedirects(t *testing.T) {
	f := newFakePSN(t)
	// An answer that redirects to a plain http URL (and carries no code): the
	// client must neither follow it nor take it for success.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, f.srv.URL+"/redirected", http.StatusFound)
	}))
	defer srv.Close()
	c := f.client()
	c.authBase = srv.URL
	_, err := c.exchangeNPSSO(context.Background(), f.npsso)
	if !isKind(err, kindAuth) {
		t.Fatalf("want auth error, got %v", err)
	}
	f.mu.Lock()
	followed := f.sawRedirect
	f.mu.Unlock()
	if followed {
		t.Error("the client followed a redirect")
	}
}

func TestTokenExchangeAndRefresh(t *testing.T) {
	f := newFakePSN(t)
	c := f.client()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	ts, err := c.exchangeCode(context.Background(), "v3.CODE", now)
	if err != nil {
		t.Fatal(err)
	}
	if ts.Access == "" || ts.Refresh == "" || !ts.AccessExpires.Equal(now.Add(time.Hour)) || ts.RefreshExpires.Before(now.Add(50*24*time.Hour)) {
		t.Errorf("tokens = %+v", ts)
	}
	f.mu.Lock()
	basic := f.sawBasic
	f.mu.Unlock()
	if !basic {
		t.Error("token request without the client authorization")
	}
	ts2, err := c.refresh(context.Background(), ts.Refresh, now)
	if err != nil || ts2.Refresh == ts.Refresh || ts2.Access == ts.Access {
		t.Fatalf("refresh = %+v, %v", ts2, err)
	}
	// The old refresh token is gone now (rotation).
	if _, err := c.refresh(context.Background(), ts.Refresh, now); !isKind(err, kindAuth) {
		t.Errorf("reusing a rotated refresh token: %v", err)
	}
	if _, err := c.exchangeCode(context.Background(), "wrong", now); !isKind(err, kindAuth) {
		t.Errorf("wrong code: %v", err)
	}
}

func TestTokenEndpointFailures(t *testing.T) {
	f := newFakePSN(t)
	c := f.client()
	now := time.Now()
	for _, tc := range []struct {
		status int
		kind   errKind
	}{{400, kindAuth}, {401, kindAuth}, {429, kindRate}, {500, kindServer}, {503, kindServer}} {
		f.mu.Lock()
		f.tokenStatus, f.retry = tc.status, "120"
		f.mu.Unlock()
		_, err := c.refresh(context.Background(), "whatever", now)
		got, ok := kindOf(err)
		if !ok || got != tc.kind {
			t.Errorf("status %d: kind %v, err %v", tc.status, got, err)
		}
		if tc.status == 429 {
			if e := err.(*apiError); e.RetryAfter != 2*time.Minute {
				t.Errorf("Retry-After = %v", e.RetryAfter)
			}
		}
	}
}

func TestUnreachableIsNetworkError(t *testing.T) {
	f := newFakePSN(t)
	c := f.client()
	f.srv.Close()
	if _, err := c.refresh(context.Background(), "x", time.Now()); !isKind(err, kindNetwork) {
		t.Errorf("refresh: %v", err)
	}
	if _, err := c.presence(context.Background(), "tok", "123"); !isKind(err, kindNetwork) {
		t.Errorf("presence: %v", err)
	}
}

func TestResponseSizeIsLimited(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"onlineId":"` + strings.Repeat("a", maxResponseBytes+10) + `"}`))
	}))
	defer srv.Close()
	c := newAPIClient()
	c.apiBase = srv.URL
	if _, err := c.onlineID(context.Background(), "tok", "me"); err == nil {
		t.Error("an oversized answer was accepted")
	}
}

func TestRetryAfterParsing(t *testing.T) {
	for in, want := range map[string]time.Duration{"": defaultRetryAfter, "abc": defaultRetryAfter, "-5": defaultRetryAfter, "30": 30 * time.Second, "99999": maxRetryAfter} {
		if got := parseRetryAfter(in); got != want {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestPresenceMapping(t *testing.T) {
	f := newFakePSN(t)
	c := f.client()
	tok := "T"
	f.mu.Lock()
	f.access[tok] = true
	f.presence["1"] = onlinePresence
	f.presence["2"] = offlineInner
	// Older shape: status and platform at the top level only; a game while offline is ignored.
	f.presence["3"] = `{"onlineStatus":"online","platform":"ps4","lastOnlineDate":"2026-12-01T09:00:00Z","gameTitleInfoList":[{"titleName":"  Gran Turismo 7 "}]}`
	f.presence["4"] = `{"primaryPlatformInfo":{"onlineStatus":"offline"},"gameTitleInfoList":[{"titleName":"ghost"}]}`
	f.presence["5"] = `{"availability":"unavailable","primaryPlatformInfo":{"onlineStatus":"online","platform":"PS5","lastOnlineDate":"not a date"}}`
	f.mu.Unlock()
	ctx := context.Background()
	for _, tc := range []struct {
		id   string
		want presence
	}{
		{"1", presence{Online: true, Platform: "PS5", Game: "Astro Bot", LastOnline: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}},
		{"2", presence{Platform: "PS5", LastOnline: time.Date(2026, 11, 30, 20, 15, 0, 0, time.UTC)}},
		{"3", presence{Online: true, Platform: "PS4", Game: "Gran Turismo 7", LastOnline: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}},
		{"4", presence{}},
		{"5", presence{Online: true, Platform: "PS5"}},
	} {
		got, err := c.presence(ctx, tok, tc.id)
		if err != nil || got != tc.want {
			t.Errorf("presence %s = %+v, %v; want %+v", tc.id, got, err, tc.want)
		}
	}
}

func TestPresenceErrors(t *testing.T) {
	f := newFakePSN(t)
	c := f.client()
	f.mu.Lock()
	f.access["T"] = true
	f.presCode["7"], f.presCode["8"], f.presCode["9"] = 403, 404, 500
	f.mu.Unlock()
	ctx := context.Background()
	for id, kind := range map[string]errKind{"7": kindForbidden, "8": kindNotFound, "9": kindServer} {
		if _, err := c.presence(ctx, "T", id); !isKind(err, kind) {
			t.Errorf("presence %s: %v", id, err)
		}
	}
	if _, err := c.presence(ctx, "BAD", "7"); !isKind(err, kindAuth) {
		t.Errorf("bad token: %v", err)
	}
	// An id that is not numeric never reaches the network.
	before := f.hit("api")
	if _, err := c.presence(ctx, "T", "../../x"); err == nil {
		t.Error("an invalid account id was accepted")
	}
	if f.hit("api") != before {
		t.Error("an invalid account id caused a request")
	}
}

func TestErrorInsideOKAnswerIsForbidden(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"error":{"code":2240526,"message":"Not permitted by access control"}}`))
	}))
	defer srv.Close()
	c := newAPIClient()
	c.apiBase = srv.URL
	if _, err := c.friends(context.Background(), "T", 10, 0); !isKind(err, kindForbidden) {
		t.Errorf("friends: %v", err)
	}
}

func TestTrophySummaryAcceptsStringAndNumber(t *testing.T) {
	f := newFakePSN(t)
	c := f.client()
	f.mu.Lock()
	f.access["T"] = true
	f.mu.Unlock()
	tr, err := c.trophySummary(context.Background(), "T")
	want := trophies{AccountID: "1111111111111111111", Level: 312, Progress: 47, Bronze: 900, Silver: 300, Gold: 120, Platinum: 25}
	if err != nil || tr != want {
		t.Fatalf("trophies = %+v, %v", tr, err)
	}
	f.mu.Lock()
	f.trophy = `{"accountId":"5","trophyLevel":7,"progress":"3","earnedTrophies":{"bronze":1}}`
	f.mu.Unlock()
	tr, err = c.trophySummary(context.Background(), "T")
	if err != nil || tr.Level != 7 || tr.Progress != 3 || tr.Bronze != 1 || tr.Platinum != 0 {
		t.Fatalf("trophies = %+v, %v", tr, err)
	}
}

func TestFriendsPaging(t *testing.T) {
	f := newFakePSN(t)
	c := f.client()
	f.mu.Lock()
	f.access["T"] = true
	for i := 0; i < 7; i++ {
		f.friends = append(f.friends, "20"+string(rune('0'+i)))
	}
	f.friends = append(f.friends, "not-numeric")
	f.mu.Unlock()
	var all []string
	offset := 0
	for pages := 0; offset >= 0 && pages < 10; pages++ {
		pg, err := c.friends(context.Background(), "T", 3, offset)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, pg.IDs...)
		offset = pg.NextOffset
	}
	if len(all) != 7 || all[0] != "200" || all[6] != "206" {
		t.Errorf("friends = %v", all)
	}
}
