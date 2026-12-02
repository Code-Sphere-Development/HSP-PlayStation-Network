package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

const ownID = "1111111111111111111"

func (r *rig) setPresence(id, inner string) {
	r.f.mu.Lock()
	r.f.presence[id] = inner
	r.f.mu.Unlock()
}

// later moves the clock far past any backoff and polls.
func (r *rig) later() {
	r.clk.advance(time.Hour)
	r.tick()
}

func (r *rig) storeText() string {
	b, err := os.ReadFile(filepath.Join(r.dir, storeFile))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func capByKey(t *testing.T, d pluginsdk.Device, key string) pluginsdk.Capability {
	t.Helper()
	for _, c := range d.Capabilities {
		if c.Key == key {
			return c
		}
	}
	t.Fatalf("device %s has no capability %s", d.ExternalID, key)
	return pluginsdk.Capability{}
}

func (r *rig) st(devID, key string) stateRec { return r.out.state(devID + "/" + key) }

func TestAddReportsDeviceWithCapabilities(t *testing.T) {
	r := newRig(t, "de")
	res := r.mustAction("add", map[string]string{"npsso": r.f.npsso})
	if res["account_id"] != ownID || res["name"] != "Collin_PSN" || res["updated"] != false {
		t.Fatalf("add = %v", res)
	}
	d, ok := r.out.devices["psn-"+ownID]
	if !ok || d.Name != "Collin_PSN" || d.Manufacturer != "Sony" {
		t.Fatalf("device = %+v", d)
	}
	want := map[string]struct{ typ, hint string }{
		keyOnline: {"binary_sensor", "presence"}, keyGame: {"sensor", ""}, keyPlatform: {"sensor", ""}, keyLastOnline: {"sensor", "timestamp"},
		keyLevel: {"sensor", ""}, keyProgress: {"sensor", ""}, keyBronze: {"sensor", ""}, keySilver: {"sensor", ""},
		keyGold: {"sensor", ""}, keyPlatinum: {"sensor", ""},
	}
	if len(d.Capabilities) != len(want) {
		t.Errorf("%d capabilities, want %d", len(d.Capabilities), len(want))
	}
	for k, w := range want {
		c := capByKey(t, d, k)
		if c.Type != w.typ || c.DisplayHint != w.hint || c.Name == "" || c.ExternalID != "psn-"+ownID+"/"+k {
			t.Errorf("%s = %+v", k, c)
		}
	}
	if capByKey(t, d, keyProgress).Attributes["unit"] != "%" {
		t.Error("progress has no unit")
	}
	// Trophies came with the sign-in; presence is still unknown.
	if s := r.st("psn-"+ownID, keyLevel); s.avail != pluginsdk.Available || s.reported["value"] != 312.0 {
		t.Errorf("level = %+v", s)
	}
	if s := r.st("psn-"+ownID, keyOnline); s.avail != pluginsdk.Unknown {
		t.Errorf("online before the first poll = %+v", s)
	}
}

func TestPollReportsOfflineAndOnline(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	id := "psn-" + ownID
	r.tick()
	if s := r.st(id, keyOnline); s.avail != pluginsdk.Available || s.reported["on"] != false {
		t.Errorf("online = %+v", s)
	}
	if s := r.st(id, keyGame); s.avail != pluginsdk.Available || s.reported["value"] != "" {
		t.Errorf("game offline = %+v", s)
	}
	if s := r.st(id, keyPlatform); s.reported["value"] != "PS5" {
		t.Errorf("platform = %+v", s)
	}
	if s := r.st(id, keyLastOnline); s.reported["value"] != "2026-11-30T20:15:00Z" {
		t.Errorf("last online = %+v", s)
	}
	r.setPresence(ownID, onlinePresence)
	r.round()
	if s := r.st(id, keyOnline); s.reported["on"] != true {
		t.Errorf("online = %+v", s)
	}
	if s := r.st(id, keyGame); s.reported["value"] != "Astro Bot" {
		t.Errorf("game = %+v", s)
	}
	if s := r.st(id, keyLastOnline); s.reported["value"] != "2026-12-01T10:00:00Z" {
		t.Errorf("last online = %+v", s)
	}
}

func TestTrophiesAreRefreshedEveryFewMinutesOnly(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	before := r.f.hit("trophies") // the sign-in read them once
	r.round()
	r.round()
	if r.f.hit("trophies") != before {
		t.Errorf("trophies polled %d times within two minutes", r.f.hit("trophies")-before)
	}
	r.f.mu.Lock()
	r.f.trophy = strings.Replace(r.f.trophy, `"platinum":25`, `"platinum":26`, 1)
	r.f.mu.Unlock()
	r.clk.advance(trophyEvery)
	r.tick()
	if s := r.st("psn-"+ownID, keyPlatinum); s.reported["value"] != 26.0 {
		t.Errorf("platinum = %+v", s)
	}
}

func TestGermanAndEnglishNames(t *testing.T) {
	for locale, want := range map[string]string{"de": "Aktuelles Spiel", "en": "Current game", "": "Aktuelles Spiel"} {
		r := newRig(t, locale)
		r.addOwn()
		d := r.out.devices["psn-"+ownID]
		if got := capByKey(t, d, keyGame).Name; got != want {
			t.Errorf("locale %q: name %q, want %q", locale, got, want)
		}
		labels := capByKey(t, d, keyGame).Attributes["value_labels"].(map[string]string)
		if labels[""] == "" {
			t.Errorf("locale %q: no label for an empty game", locale)
		}
	}
}

func TestAddWithWrongNPSSO(t *testing.T) {
	r := newRig(t, "de")
	wrong := strings.Repeat("Q", 64)
	_, err := r.action("add", map[string]string{"npsso": wrong})
	if errCodeOf(err) != "invalid_npsso" {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), wrong) {
		t.Error("the error contains the value")
	}
	if len(r.h.accounts) != 0 || len(r.out.devices) != 0 {
		t.Error("an account was created")
	}
	// A value of the wrong shape is rejected before any request.
	hits := r.f.hit("authorize")
	if _, err := r.action("add", map[string]string{"npsso": "nope"}); errCodeOf(err) != "invalid_npsso" {
		t.Errorf("err = %v", err)
	}
	if r.f.hit("authorize") != hits {
		t.Error("a request was sent for an invalid value")
	}
	for _, bad := range []any{map[string]string{}, map[string]any{"npsso": r.f.npsso, "x": 1}, "str"} {
		if _, err := r.action("add", bad); errCodeOf(err) == "" {
			t.Errorf("payload %v accepted", bad)
		}
	}
}

func TestAddErrorBranches(t *testing.T) {
	r := newRig(t, "de")
	r.f.mu.Lock()
	r.f.tokenStatus = 500
	r.f.mu.Unlock()
	if _, err := r.action("add", map[string]string{"npsso": r.f.npsso}); errCodeOf(err) != "psn_error" {
		t.Errorf("token 500: %v", err)
	}
	r.f.mu.Lock()
	r.f.tokenStatus, r.f.retry = 429, "10"
	r.f.mu.Unlock()
	if _, err := r.action("add", map[string]string{"npsso": r.f.npsso}); errCodeOf(err) != "rate_limited" {
		t.Errorf("token 429: %v", err)
	}
	r.f.mu.Lock()
	r.f.tokenStatus = 0
	r.f.trophy = `{"accountId":"nope"}`
	r.f.mu.Unlock()
	if _, err := r.action("add", map[string]string{"npsso": r.f.npsso}); errCodeOf(err) != "account_lookup_failed" {
		t.Errorf("bad account id: %v", err)
	}
	r.f.srv.Close()
	if _, err := r.action("add", map[string]string{"npsso": r.f.npsso}); errCodeOf(err) != "network_error" {
		t.Errorf("network: %v", err)
	}
	if len(r.h.accounts) != 0 {
		t.Error("a failed sign-in left an account")
	}
}

func TestAddWithoutDataDirFails(t *testing.T) {
	r := newRig(t, "de")
	r.h.dataDir = ""
	if _, err := r.action("add", map[string]string{"npsso": r.f.npsso}); errCodeOf(err) != "storage_failed" {
		t.Errorf("err = %v", err)
	}
	if len(r.h.accounts) != 0 || len(r.out.devices) != 0 {
		t.Error("an account that cannot be saved was kept")
	}
}

func TestTokensAreStoredPrivatelyAndNPSSOIsNot(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.tick()
	st := r.storeText()
	if !strings.Contains(st, "REFRESH-") {
		t.Error("the refresh token is not stored")
	}
	for _, secret := range []string{r.f.npsso, "ACCESS-"} {
		if strings.Contains(st, secret) {
			t.Errorf("store contains %q", secret[:6])
		}
	}
	fi, err := os.Stat(filepath.Join(r.dir, storeFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v", fi.Mode(), err)
	}
}

func TestAddAgainUpdatesAndKeepsFriends(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.f.mu.Lock()
	r.f.friends, r.f.names["301"] = []string{"301"}, "Pal"
	r.f.mu.Unlock()
	r.mustAction("set_friends", map[string]any{"account_id": ownID, "friends": []friendRef{{"301", "Pal"}}})
	res := r.mustAction("add", map[string]string{"npsso": r.f.npsso})
	if res["updated"] != true {
		t.Errorf("add = %v", res)
	}
	if n := len(r.h.accounts[ownID].rec.Friends); n != 1 {
		t.Errorf("%d friends after signing in again", n)
	}
	if len(r.h.accounts) != 1 {
		t.Error("a second account appeared")
	}
}

func TestAccessTokenIsRenewedBeforeItEndsAndRefreshTokenRotates(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	first := r.h.accounts[ownID].rec.RefreshToken
	r.tick()
	if r.f.hit("token-refresh") != 0 {
		t.Fatal("refreshed although the token is fresh")
	}
	r.clk.advance(time.Hour - 30*time.Second) // inside the safety margin
	r.tick()
	if r.f.hit("token-refresh") != 1 {
		t.Fatalf("%d refreshes, want 1", r.f.hit("token-refresh"))
	}
	now := r.h.accounts[ownID].rec.RefreshToken
	if now == first || !strings.Contains(r.storeText(), now) || strings.Contains(r.storeText(), first) {
		t.Error("the rotated refresh token was not stored")
	}
	if s := r.st("psn-"+ownID, keyOnline); s.avail != pluginsdk.Available {
		t.Errorf("online = %+v", s)
	}
}

func TestRefreshTokenWithoutRotationIsKept(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.f.mu.Lock()
	r.f.rotate = false
	r.f.mu.Unlock()
	first := r.h.accounts[ownID].rec.RefreshToken
	r.clk.advance(2 * time.Hour)
	r.tick()
	if r.h.accounts[ownID].rec.RefreshToken != first || r.f.hit("token-refresh") != 1 {
		t.Error("the refresh token changed without a new one")
	}
	if s := r.st("psn-"+ownID, keyOnline); s.avail != pluginsdk.Available {
		t.Errorf("online = %+v", s)
	}
}

func TestRejectedAccessTokenIsRefreshedOnceAndRetried(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.tick()
	r.f.mu.Lock()
	r.f.access = map[string]bool{} // Sony forgot the access token
	r.f.mu.Unlock()
	r.setPresence(ownID, onlinePresence)
	r.round()
	if r.f.hit("token-refresh") != 1 {
		t.Errorf("%d refreshes", r.f.hit("token-refresh"))
	}
	if s := r.st("psn-"+ownID, keyOnline); s.avail != pluginsdk.Available || s.reported["on"] != true {
		t.Errorf("online = %+v", s)
	}
	if r.out.count("warn") != 0 {
		t.Errorf("warnings: %s", r.out.allLogs())
	}
}

func TestRefreshTokenRejectedNeedsNewSignIn(t *testing.T) {
	r := newRig(t, "en")
	r.addOwn()
	r.tick()
	r.f.mu.Lock()
	r.f.refresh = map[string]bool{} // expired after two months
	r.f.access = map[string]bool{}
	r.f.mu.Unlock()
	id := "psn-" + ownID
	r.round()
	for _, k := range append(append([]string{}, presenceKeys...), trophyKeys...) {
		s := r.st(id, k)
		if s.avail != pluginsdk.Unavailable || !strings.Contains(s.reason, "Sign-in expired") {
			t.Errorf("%s = %+v", k, s)
		}
	}
	items := r.mustAction("list", nil)["accounts"].([]any)
	if items[0].(map[string]any)["status"] != "login_required" {
		t.Errorf("list = %v", items)
	}
	// One warning, no further requests while the sign-in is missing.
	hits := r.f.hit("token")
	for i := 0; i < 3; i++ {
		r.round()
	}
	if r.out.count("warn") != 1 || r.f.hit("token") != hits {
		t.Errorf("warnings %d (%s), token requests %d -> %d", r.out.count("warn"), r.out.allLogs(), hits, r.f.hit("token"))
	}
	// Signing in again brings the device back.
	r.f.mu.Lock()
	r.f.presence[ownID] = onlinePresence
	r.f.mu.Unlock()
	res := r.mustAction("add", map[string]string{"npsso": r.f.npsso})
	if res["updated"] != true {
		t.Errorf("add = %v", res)
	}
	r.tick()
	if s := r.st(id, keyOnline); s.avail != pluginsdk.Available || s.reported["on"] != true {
		t.Errorf("online after signing in again = %+v", s)
	}
	if s := r.st(id, keyLevel); s.avail != pluginsdk.Available {
		t.Errorf("level after signing in again = %+v", s)
	}
}

func TestUnreachableBecomesUnavailableWithOneWarningAndRecovers(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.tick()
	id := "psn-" + ownID
	r.f.mu.Lock()
	r.f.apiCode = 503
	r.f.mu.Unlock()
	for i := 0; i < 4; i++ {
		r.later()
	}
	s := r.st(id, keyOnline)
	if s.avail != pluginsdk.Unavailable || s.reason != pluginsdk.ReasonNoResponse {
		t.Errorf("online = %+v", s)
	}
	if r.st(id, keyLevel).avail != pluginsdk.Unavailable {
		t.Error("trophies stay available although the account is unreachable")
	}
	if r.out.count("warn") != 1 {
		t.Errorf("%d warnings: %s", r.out.count("warn"), r.out.allLogs())
	}
	r.f.mu.Lock()
	r.f.apiCode = 0
	r.f.mu.Unlock()
	r.later()
	if s := r.st(id, keyOnline); s.avail != pluginsdk.Available {
		t.Errorf("online after recovery = %+v", s)
	}
	if r.out.count("info") < 1 {
		t.Error("no message about the recovery")
	}
}

func TestFailuresBackOffExponentially(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.tick()
	r.f.mu.Lock()
	r.f.apiCode = 500
	r.f.mu.Unlock()
	r.round() // 1st failure: next in 60 s
	h1 := r.f.hit("api")
	r.clk.advance(30 * time.Second)
	r.tick()
	if r.f.hit("api") != h1 {
		t.Error("polled again within the interval")
	}
	r.clk.advance(40 * time.Second)
	r.tick() // 2nd failure: next in 120 s
	h2 := r.f.hit("api")
	r.clk.advance(90 * time.Second)
	r.tick()
	if r.f.hit("api") != h2 {
		t.Error("no backoff after the second failure")
	}
	if got := backoff(time.Hour, 5); got != time.Hour {
		t.Errorf("backoff(1h) = %v", got)
	}
	if got := backoff(time.Minute, 10); got != maxBackoff {
		t.Errorf("backoff cap = %v", got)
	}
}

func TestRateLimitPausesAndKeepsStates(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.setPresence(ownID, onlinePresence)
	r.tick()
	id := "psn-" + ownID
	r.f.mu.Lock()
	r.f.apiCode, r.f.retry = 429, "300"
	r.f.mu.Unlock()
	r.round()
	hits := r.f.hit("api")
	for i := 0; i < 3; i++ { // 3 minutes: still paused
		r.clk.advance(61 * time.Second)
		r.tick()
	}
	if r.f.hit("api") != hits {
		t.Error("polled during the Retry-After pause")
	}
	if s := r.st(id, keyOnline); s.avail != pluginsdk.Available || s.reported["on"] != true {
		t.Errorf("the last state was not kept: %+v", s)
	}
	if r.out.count("warn") != 1 {
		t.Errorf("%d warnings", r.out.count("warn"))
	}
	r.f.mu.Lock()
	r.f.apiCode = 0
	r.f.mu.Unlock()
	r.clk.advance(3 * time.Minute)
	r.tick()
	if r.f.hit("api") == hits {
		t.Error("did not resume after the pause")
	}
}

func TestRestartUsesStoredRefreshToken(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.tick()
	r.f.mu.Lock()
	r.f.access = map[string]bool{}
	r.f.onlineID = "NewName"
	r.f.mu.Unlock()
	r.restart()
	if d, ok := r.out.devices["psn-"+ownID]; !ok || d.Name != "Collin_PSN" {
		t.Fatalf("device after restart = %+v", d)
	}
	r.tick()
	if r.f.hit("token-refresh") < 1 {
		t.Error("the stored refresh token was not used")
	}
	if s := r.st("psn-"+ownID, keyOnline); s.avail != pluginsdk.Available {
		t.Errorf("online = %+v", s)
	}
	// A renamed PSN account renames the device.
	if d := r.out.devices["psn-"+ownID]; d.Name != "NewName" {
		t.Errorf("device name = %q", d.Name)
	}
	if !strings.Contains(r.storeText(), "NewName") {
		t.Error("the new name was not stored")
	}
}

func TestListIsSortedByName(t *testing.T) {
	r := newRig(t, "de")
	r.h.mu.Lock()
	for id, n := range map[string]string{"3": "charlie", "1": "Bravo", "2": "alpha", "4": "bravo"} {
		r.h.accounts[id] = &acct{rec: account{AccountID: id, Name: n, RefreshToken: "t"}, status: "unknown"}
	}
	r.h.mu.Unlock()
	items := r.mustAction("list", nil)["accounts"].([]any)
	var got []string
	for _, it := range items {
		got = append(got, it.(map[string]any)["account_id"].(string))
	}
	if strings.Join(got, ",") != "2,1,4,3" {
		t.Errorf("order = %v", got)
	}
	if st := r.mustAction("status", nil); st["accounts"] != 4.0 || st["poll_seconds"] != 60.0 {
		t.Errorf("status = %v", st)
	}
}

// --- friends --------------------------------------------------------------------

func (r *rig) setFriends(ids ...string) {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	r.f.friends = ids
	for _, id := range ids {
		if _, ok := r.f.names[id]; !ok {
			r.f.names[id] = "Friend" + id
		}
	}
}

func TestFriendsAreListedPageByPageWithNamesAndCached(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	var ids []string
	for i := 0; i < 60; i++ {
		ids = append(ids, fmt.Sprintf("%d", 1000+i))
	}
	r.setFriends(ids...)
	var all []map[string]any
	offset := any(0.0)
	pages := 0
	for offset != nil {
		res := r.mustAction("friends", map[string]any{"account_id": ownID, "offset": offset})
		for _, f := range res["friends"].([]any) {
			all = append(all, f.(map[string]any))
		}
		offset = res["next_offset"]
		pages++
		if pages > 10 {
			t.Fatal("too many pages")
		}
	}
	if pages != 3 || len(all) != 60 {
		t.Fatalf("%d pages, %d friends", pages, len(all))
	}
	if all[0]["name"] != "Friend1000" || all[0]["tracked"] != false {
		t.Errorf("first = %v", all[0])
	}
	profiles := r.f.hit("profiles")
	r.mustAction("friends", map[string]any{"account_id": ownID, "offset": 0})
	// Only the own name (from the sign-in) and the 60 friends were looked up; the second round used the cache.
	if r.f.hit("profiles") != profiles {
		t.Errorf("profiles looked up again (%d -> %d)", profiles, r.f.hit("profiles"))
	}
}

func TestFriendsErrors(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.setFriends("401", "402")
	if _, err := r.action("friends", map[string]any{"account_id": "999"}); errCodeOf(err) != "not_found" {
		t.Errorf("unknown account: %v", err)
	}
	if _, err := r.action("friends", map[string]any{"account_id": ownID, "offset": -1}); errCodeOf(err) != "invalid_args" {
		t.Errorf("offset: %v", err)
	}
	// A friend whose profile cannot be read still shows up, by number.
	r.f.mu.Lock()
	delete(r.f.names, "402")
	r.f.mu.Unlock()
	res := r.mustAction("friends", map[string]any{"account_id": ownID})
	fs := res["friends"].([]any)
	if len(fs) != 2 || fs[0].(map[string]any)["name"] != "402" { // sorted by name: digits first
		t.Errorf("friends = %v", fs)
	}
	// Hidden list.
	r.f.mu.Lock()
	r.f.apiCode = 403
	r.f.mu.Unlock()
	if _, err := r.action("friends", map[string]any{"account_id": ownID, "offset": 25}); errCodeOf(err) != "friends_hidden" {
		t.Errorf("hidden: %v", err)
	}
	r.f.mu.Lock()
	r.f.apiCode, r.f.retry = 429, "30"
	r.f.mu.Unlock()
	if _, err := r.action("friends", map[string]any{"account_id": ownID, "offset": 25}); errCodeOf(err) != "rate_limited" {
		t.Errorf("rate: %v", err)
	}
}

func TestFriendsRateLimitedDuringNameLookup(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.setFriends("501")
	r.f.mu.Lock()
	r.f.profCode = 429
	r.f.mu.Unlock()
	if _, err := r.action("friends", map[string]any{"account_id": ownID}); errCodeOf(err) != "rate_limited" {
		t.Errorf("err = %v", err)
	}
	// Nothing half-resolved was cached.
	r.f.mu.Lock()
	r.f.profCode = 0
	r.f.mu.Unlock()
	res := r.mustAction("friends", map[string]any{"account_id": ownID})
	if res["friends"].([]any)[0].(map[string]any)["name"] != "Friend501" {
		t.Errorf("friends = %v", res)
	}
}

func TestSetFriendsCreatesFriendDevicesAndPollsThem(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.setFriends("301", "302", "303")
	r.setPresence("301", onlinePresence)
	r.f.mu.Lock()
	r.f.presCode["302"] = 403 // does not share
	r.f.mu.Unlock()
	res := r.mustAction("set_friends", map[string]any{"account_id": ownID,
		"friends": []friendRef{{"302", "Zed"}, {"301", "Anna"}}})
	if res["friends"] != 2.0 {
		t.Fatalf("set_friends = %v", res)
	}
	a, z := r.out.devices["psn-301"], r.out.devices["psn-302"]
	if a.Name != "Anna" || z.Name != "Zed" || len(a.Capabilities) != 4 {
		t.Fatalf("devices: %+v / %+v", a, z)
	}
	if _, ok := r.out.devices["psn-303"]; ok {
		t.Error("an unselected friend became a device")
	}
	if s := r.st("psn-301", keyOnline); s.avail != pluginsdk.Unknown {
		t.Errorf("before the poll: %+v", s)
	}
	r.tick()
	if s := r.st("psn-301", keyOnline); s.avail != pluginsdk.Available || s.reported["on"] != true {
		t.Errorf("friend online = %+v", s)
	}
	if s := r.st("psn-301", keyGame); s.reported["value"] != "Astro Bot" {
		t.Errorf("friend game = %+v", s)
	}
	s := r.st("psn-302", keyOnline)
	if s.avail != pluginsdk.Unavailable || !strings.Contains(s.reason, "Freigabe") {
		t.Errorf("private friend = %+v", s)
	}
	if r.out.count("warn") != 1 {
		t.Errorf("warnings: %s", r.out.allLogs())
	}
	r.round()
	r.round()
	if r.out.count("warn") != 1 {
		t.Errorf("a private friend warns on every poll: %s", r.out.allLogs())
	}
	// The list shows the selection as tracked.
	fl := r.mustAction("friends", map[string]any{"account_id": ownID})["friends"].([]any)
	tracked := 0
	for _, f := range fl {
		if f.(map[string]any)["tracked"] == true {
			tracked++
		}
	}
	if tracked != 2 {
		t.Errorf("%d tracked", tracked)
	}
	// Deselecting removes the device.
	r.mustAction("set_friends", map[string]any{"account_id": ownID, "friends": []friendRef{{"301", "Anna"}}})
	if _, ok := r.out.devices["psn-302"]; ok {
		t.Error("deselected friend device remains")
	}
	// The selection survives a restart.
	r.restart()
	if _, ok := r.out.devices["psn-301"]; !ok {
		t.Error("friend device missing after restart")
	}
}

func TestFriendPresenceFailureShowsUnavailable(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.setFriends("301")
	r.mustAction("set_friends", map[string]any{"account_id": ownID, "friends": []friendRef{{"301", "Anna"}}})
	r.f.mu.Lock()
	r.f.presCode["301"] = 500
	r.f.mu.Unlock()
	r.tick()
	if s := r.st("psn-301", keyOnline); s.avail != pluginsdk.Unavailable || s.reason != pluginsdk.ReasonNoResponse {
		t.Errorf("friend = %+v", s)
	}
	if s := r.st("psn-"+ownID, keyOnline); s.avail != pluginsdk.Available {
		t.Errorf("the own account must not suffer: %+v", s)
	}
	r.f.mu.Lock()
	delete(r.f.presCode, "301")
	r.f.mu.Unlock()
	r.round()
	if s := r.st("psn-301", keyOnline); s.avail != pluginsdk.Available {
		t.Errorf("friend after recovery = %+v", s)
	}
}

func TestSetFriendsValidation(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	var many []friendRef
	for i := 0; i <= maxTrackedFriends; i++ {
		many = append(many, friendRef{fmt.Sprintf("%d", 700+i), "n"})
	}
	for name, tc := range map[string]struct {
		payload any
		code    string
	}{
		"too many":    {map[string]any{"account_id": ownID, "friends": many}, "too_many_friends"},
		"self":        {map[string]any{"account_id": ownID, "friends": []friendRef{{ownID, "me"}}}, "invalid_args"},
		"duplicate":   {map[string]any{"account_id": ownID, "friends": []friendRef{{"5", "a"}, {"5", "b"}}}, "invalid_args"},
		"bad id":      {map[string]any{"account_id": ownID, "friends": []friendRef{{"../x", "a"}}}, "invalid_args"},
		"control":     {map[string]any{"account_id": ownID, "friends": []friendRef{{"5", "a\nb"}}}, "invalid_args"},
		"unknown":     {map[string]any{"account_id": "42", "friends": []friendRef{}}, "not_found"},
		"extra field": {map[string]any{"account_id": ownID, "friends": []friendRef{}, "x": 1}, "invalid_args"},
	} {
		if _, err := r.action("set_friends", tc.payload); errCodeOf(err) != tc.code {
			t.Errorf("%s: err = %v, want %s", name, err, tc.code)
		}
	}
	// The maximum is allowed; an empty name falls back to the number.
	if _, err := r.action("set_friends", map[string]any{"account_id": ownID, "friends": many[:maxTrackedFriends]}); err != nil {
		t.Errorf("max: %v", err)
	}
	r.mustAction("set_friends", map[string]any{"account_id": ownID, "friends": []friendRef{{"5", ""}}})
	if r.out.devices["psn-5"].Name != "5" {
		t.Errorf("name = %q", r.out.devices["psn-5"].Name)
	}
}

// addSecond signs a second account in by changing what the fake knows.
func (r *rig) addSecond(id, name string) {
	r.t.Helper()
	r.f.mu.Lock()
	r.f.npsso = "S" + strings.Repeat("c3D4", 15) + "y"
	r.f.accountID, r.f.onlineID = id, name
	r.f.trophy = fmt.Sprintf(`{"accountId":%q,"trophyLevel":1,"progress":0,"earnedTrophies":{}}`, id)
	r.f.mu.Unlock()
	r.addOwn()
}

func TestFriendTrackedByTwoAccountsIsOneDeviceAndPolledOnce(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.addSecond("2222222222222222222", "Second")
	r.setFriends("301", "2222222222222222222")
	// Both track 301; the first also tracks the second account (an own account).
	r.mustAction("set_friends", map[string]any{"account_id": ownID,
		"friends": []friendRef{{"301", "Anna"}, {"2222222222222222222", "Second"}}})
	r.mustAction("set_friends", map[string]any{"account_id": "2222222222222222222", "friends": []friendRef{{"301", "Anna"}}})
	friendDevices := 0
	for id := range r.out.devices {
		if id == "psn-301" {
			friendDevices++
		}
	}
	if friendDevices != 1 || len(r.out.devices) != 3 {
		t.Fatalf("devices: %v", keysOf(r.out.devices))
	}
	if r.out.devices["psn-2222222222222222222"].Name != "Second" || len(r.out.devices["psn-2222222222222222222"].Capabilities) != 10 {
		t.Error("an own account must stay a full account device")
	}
	r.tick()
	if n := r.f.hit("presence-301"); n != 1 {
		t.Errorf("friend polled %d times in one round", n)
	}
	// If the account that polls loses its sign-in, the other one takes over.
	r.f.mu.Lock()
	r.f.refresh = map[string]bool{}
	r.f.access = map[string]bool{}
	r.f.mu.Unlock()
	r.round() // both fail: nobody can poll
	if s := r.st("psn-301", keyOnline); s.avail != pluginsdk.Unavailable {
		t.Errorf("friend without any usable account = %+v", s)
	}
}

func TestFriendIsTakenOverByTheOtherAccount(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.addSecond("2222222222222222222", "Second")
	r.setFriends("301")
	r.setPresence("301", onlinePresence)
	for _, id := range []string{ownID, "2222222222222222222"} {
		r.mustAction("set_friends", map[string]any{"account_id": id, "friends": []friendRef{{"301", "Anna"}}})
	}
	r.tick()
	// Only the first account loses its sign-in.
	r.h.mu.Lock()
	first := r.h.accounts[ownID]
	r.h.mu.Unlock()
	r.h.markNeedLogin(first)
	before := r.f.hit("presence-301")
	r.round()
	if r.f.hit("presence-301") != before+1 {
		t.Errorf("the second account did not take over (%d -> %d)", before, r.f.hit("presence-301"))
	}
	if s := r.st("psn-301", keyOnline); s.avail != pluginsdk.Available || s.reported["on"] != true {
		t.Errorf("friend = %+v", s)
	}
}

func keysOf[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestRemoveAccountRemovesItsDevices(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.addSecond("2222222222222222222", "Second")
	r.setFriends("301", "302")
	r.mustAction("set_friends", map[string]any{"account_id": ownID, "friends": []friendRef{{"301", "A"}, {"302", "B"}}})
	r.mustAction("set_friends", map[string]any{"account_id": "2222222222222222222", "friends": []friendRef{{"302", "B"}}})
	r.mustAction("remove", map[string]string{"account_id": ownID})
	if _, ok := r.out.devices["psn-"+ownID]; ok {
		t.Error("account device remains")
	}
	if _, ok := r.out.devices["psn-301"]; ok {
		t.Error("friend device of the removed account remains")
	}
	if _, ok := r.out.devices["psn-302"]; !ok {
		t.Error("a friend still tracked by another account was removed")
	}
	if strings.Contains(r.storeText(), "REFRESH-1\"") && !strings.Contains(r.storeText(), "2222222222222222222") {
		t.Error("store not updated")
	}
	if _, err := r.action("remove", map[string]string{"account_id": ownID}); errCodeOf(err) != "not_found" {
		t.Errorf("second remove: %v", err)
	}
	r.restart()
	if _, ok := r.out.devices["psn-"+ownID]; ok {
		t.Error("removed account came back after a restart")
	}
}

func TestTooManyAccounts(t *testing.T) {
	r := newRig(t, "de")
	r.h.mu.Lock()
	for i := 0; i < maxAccounts; i++ {
		id := fmt.Sprintf("%d", 9000+i)
		r.h.accounts[id] = &acct{rec: account{AccountID: id, Name: "n", RefreshToken: "t"}}
	}
	r.h.mu.Unlock()
	if _, err := r.action("add", map[string]string{"npsso": r.f.npsso}); errCodeOf(err) != "too_many" {
		t.Errorf("err = %v", err)
	}
}

func TestSecretsNeverAppearInLogsStatesOrAnswers(t *testing.T) {
	r := newRig(t, "de")
	var answers []string
	collect := func(m map[string]any) {
		b, _ := json.Marshal(m)
		answers = append(answers, string(b))
	}
	collect(r.mustAction("add", map[string]string{"npsso": r.f.npsso}))
	r.setFriends("301")
	collect(r.mustAction("friends", map[string]any{"account_id": ownID}))
	collect(r.mustAction("set_friends", map[string]any{"account_id": ownID, "friends": []friendRef{{"301", "A"}}}))
	r.tick()
	r.clk.advance(2 * time.Hour)
	r.tick() // token refresh
	r.f.mu.Lock()
	r.f.apiCode = 500
	r.f.mu.Unlock()
	r.later()
	collect(r.mustAction("list", nil))
	collect(r.mustAction("status", nil))
	// Errors of a failed sign-in.
	_, err := r.action("add", map[string]string{"npsso": strings.Repeat("Z", 64)})
	answers = append(answers, err.Error())
	r.f.mu.Lock()
	r.f.refresh = map[string]bool{}
	r.f.access = map[string]bool{}
	r.f.apiCode = 0
	r.f.mu.Unlock()
	r.later()

	everything := r.out.allLogs() + strings.Join(answers, "\n")
	r.out.mu.Lock()
	b, _ := json.Marshal(r.out.states)
	d, _ := json.Marshal(r.out.devices)
	r.out.mu.Unlock()
	everything += string(b) + string(d)
	for _, secret := range []string{r.f.npsso, strings.Repeat("Z", 64), "ACCESS-", "REFRESH-", "Basic ", "Bearer "} {
		if strings.Contains(everything, secret) {
			t.Errorf("output contains %q", secret)
		}
	}
}

func TestConfigChangedAppliesLiveAndRejectsInvalid(t *testing.T) {
	r := newRig(t, "de")
	r.addOwn()
	r.tick()
	if err := r.h.ConfigChanged(r.ctx, json.RawMessage(`{"poll_seconds":5}`)); err == nil {
		t.Error("an invalid configuration was accepted")
	}
	if r.h.cfg.PollSeconds != 60 {
		t.Error("the running configuration changed")
	}
	if err := r.h.ConfigChanged(r.ctx, json.RawMessage(`{"poll_seconds":30}`)); err != nil {
		t.Fatal(err)
	}
	hits := r.f.hit("presence")
	r.clk.advance(31 * time.Second)
	r.tick()
	if r.f.hit("presence") != hits+1 {
		t.Error("the new interval did not apply at once")
	}
}

func TestInvalidStartConfigFallsBackToDefaults(t *testing.T) {
	r := newRig(t, "de")
	h := &handler{dataDir: r.dir, api: r.f.client(), now: r.clk.now, manual: true}
	out := newSink()
	if err := h.start(r.ctx, out, json.RawMessage(`{"poll_seconds":1}`)); err != nil {
		t.Fatal(err)
	}
	if h.cfg.PollSeconds != defaultPollSeconds || out.count("warn") != 1 {
		t.Errorf("cfg %+v, logs %s", h.cfg, out.allLogs())
	}
}

func TestCommandSnapshotAndUnknownAction(t *testing.T) {
	r := newRig(t, "de")
	if err := r.h.Command(r.ctx, "x", "press", nil); errCodeOf(err) != "unsupported" {
		t.Errorf("command: %v", err)
	}
	if _, _, err := r.h.Snapshot(r.ctx, "x"); errCodeOf(err) != "unsupported" {
		t.Errorf("snapshot: %v", err)
	}
	if _, err := r.action("nope", nil); errCodeOf(err) != "unknown_action" {
		t.Errorf("action: %v", err)
	}
}

func TestCleanShutdownStopsTheLoop(t *testing.T) {
	r := newRig(t, "de")
	h := &handler{dataDir: r.dir, api: r.f.client(), tickEvery: 5 * time.Millisecond}
	ctx, cancel := context.WithCancel(r.ctx)
	if err := h.start(ctx, newSink(), nil); err != nil {
		t.Fatal(err)
	}
	cancel()
	done := make(chan struct{})
	go func() { h.loop(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("loop did not stop")
	}
}
