package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sampleAccount(id, name string) account {
	return account{AccountID: id, Name: name, RefreshToken: "REFRESH-SECRET-" + id,
		RefreshExpires: time.Date(2027, 1, 30, 0, 0, 0, 0, time.UTC),
		Friends:        []friendRef{{AccountID: "999", Name: "Pal"}}}
}

func TestStoreRoundTripAndMode(t *testing.T) {
	s := store{t.TempDir()}
	in := []account{sampleAccount("222", "B"), sampleAccount("111", "A")}
	if err := s.save(in); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(s.path())
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", st.Mode().Perm())
	}
	got, skipped, err := s.load()
	if err != nil || skipped != 0 {
		t.Fatalf("load: %v, skipped %d", err, skipped)
	}
	if len(got) != 2 || got[0].AccountID != "111" || got[1].AccountID != "222" {
		t.Fatalf("load = %+v", got)
	}
	if got[0].RefreshToken != "REFRESH-SECRET-111" || len(got[0].Friends) != 1 || !got[0].RefreshExpires.Equal(in[1].RefreshExpires) {
		t.Errorf("record = %+v", got[0])
	}
	// No temporary file is left behind.
	entries, _ := os.ReadDir(s.dir)
	if len(entries) != 1 {
		t.Errorf("directory has %d entries", len(entries))
	}
}

func TestStoreMissingFileAndNoDir(t *testing.T) {
	got, skipped, err := store{t.TempDir()}.load()
	if err != nil || skipped != 0 || got != nil {
		t.Errorf("missing file: %v %d %v", got, skipped, err)
	}
	if _, _, err := (store{}).load(); err != nil {
		t.Error(err)
	}
	if err := (store{}).save(nil); err == nil {
		t.Error("save without a data directory succeeded")
	}
}

func TestStoreSkipsInvalidEntriesAndErrorsHideContents(t *testing.T) {
	dir := t.TempDir()
	good := sampleAccount("111", "Good")
	bad := []account{
		{AccountID: "abc", Name: "x", RefreshToken: "t"},
		{AccountID: "5", Name: "", RefreshToken: "t"},
		{AccountID: "6", Name: "x", RefreshToken: ""},
		{AccountID: "7", Name: "x\x00", RefreshToken: "t"},
		{AccountID: "8", Name: "x", RefreshToken: "t", Friends: []friendRef{{AccountID: "8", Name: "self"}}},
		{AccountID: "9", Name: "x", RefreshToken: "t", Friends: []friendRef{{AccountID: "1", Name: "a"}, {AccountID: "1", Name: "b"}}},
		good, good, // the repeated one is skipped
	}
	raw, _ := json.Marshal(storedFile{Version: 1, Accounts: bad})
	if err := os.WriteFile(filepath.Join(dir, storeFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, skipped, err := store{dir}.load()
	if err != nil || len(got) != 1 || skipped != 7 {
		t.Fatalf("got %d, skipped %d, err %v", len(got), skipped, err)
	}
	if err := os.WriteFile(filepath.Join(dir, storeFile), []byte(`{"accounts":[{"refresh_token":"SECRET-TOKEN"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (store{dir}).load(); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("error = %v", err)
	}
}

func TestCleanName(t *testing.T) {
	if n, ok := cleanName("  Collin_PSN "); !ok || n != "Collin_PSN" {
		t.Error(n, ok)
	}
	if _, ok := cleanName(strings.Repeat("ä", maxNameLen+1)); ok {
		t.Error("long name accepted")
	}
	if _, ok := cleanName("a\nb"); ok {
		t.Error("control character accepted")
	}
}

func TestConfig(t *testing.T) {
	c, err := parseConfig(nil)
	if err != nil || c.PollSeconds != defaultPollSeconds {
		t.Errorf("default %+v %v", c, err)
	}
	c, err = parseConfig(json.RawMessage(`{"poll_seconds":120}`))
	if err != nil || c.pollEvery() != 2*time.Minute {
		t.Errorf("120: %+v %v", c, err)
	}
	for _, bad := range []string{`{"poll_seconds":29}`, `{"poll_seconds":3601}`, `[1]`, `{"poll_seconds":"x"}`} {
		if _, err := parseConfig(json.RawMessage(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestNames(t *testing.T) {
	for in, want := range map[string]string{"de": "de", "EN": "en", "en-GB": "en", "de_DE": "de", "": "de", "fr": "de"} {
		if got := normalizeLocale(in); got != want {
			t.Errorf("normalizeLocale(%q) = %q, want %q", in, got, want)
		}
	}
	keys := append(append([]string{}, presenceKeys...), trophyKeys...)
	keys = append(keys, "no_game", "model_own", "model_friend", "reason_login", "reason_private")
	for _, k := range keys {
		if textDE[k] == "" || textEN[k] == "" {
			t.Errorf("key %s: de %q, en %q", k, textDE[k], textEN[k])
		}
	}
	if len(textDE) != len(textEN) {
		t.Error("text tables differ in size")
	}
	if text("en", keyGame) != "Current game" || text("de", keyGame) != "Aktuelles Spiel" || text("xx", keyGame) != "Aktuelles Spiel" {
		t.Error("names do not follow the locale")
	}
}
