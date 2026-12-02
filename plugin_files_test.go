package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The core validates the manifest itself (make check runs market pack).
// These tests check what market pack does not: the declared values, the
// configuration schema and the texts.

func readTexts(t *testing.T) map[string]map[string]string {
	t.Helper()
	texts := map[string]map[string]string{}
	for _, lang := range []string{"de", "en"} {
		b, err := os.ReadFile(filepath.Join("plugin", "i18n", lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		tx := map[string]string{}
		if err := json.Unmarshal(b, &tx); err != nil {
			t.Fatal(err)
		}
		texts[lang] = tx
	}
	return texts
}

func TestManifest(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("plugin", "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		line, _, _ = strings.Cut(line, "#")
		k, v, ok := strings.Cut(line, ":")
		if ok && !strings.HasPrefix(k, " ") {
			got[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	want := map[string]string{"id": "psn", "name": "{de: PlayStation Network, en: PlayStation Network}", "version": "0.2.0", "protocol": "1",
		"executable": "plugin-psn", "config_schema": "schema.json", "translations": "i18n"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	for _, k := range []string{"builtin", "needs", "provides"} {
		if _, ok := got[k]; ok {
			t.Errorf("unexpected %s in the manifest", k)
		}
	}
	checkUI(t, string(raw))
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(got["version"]) {
		t.Errorf("version %q", got["version"])
	}
}

func TestSchema(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("plugin", "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Type       string   `json:"type"`
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type    string `json:"type"`
			Title   string `json:"title"`
			Default any    `json:"default"`
			Min     *int   `json:"minimum"`
			Max     *int   `json:"maximum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if s.Type != "object" || len(s.Required) != 0 || len(s.Properties) != 1 {
		t.Errorf("schema = %+v", s)
	}
	p := s.Properties["poll_seconds"]
	if p.Type != "integer" || p.Min == nil || *p.Min != minPollSeconds || p.Max == nil || *p.Max != maxPollSeconds || p.Default != float64(defaultPollSeconds) {
		t.Errorf("poll_seconds = %+v", p)
	}
	for _, lang := range []string{"de", "en"} {
		tx := readTexts(t)[lang]
		for name, pr := range s.Properties {
			if pr.Title == "" || tx[pr.Title] == "" {
				t.Errorf("%s: no %s text for %q", name, lang, pr.Title)
			}
		}
	}
}

func TestTextsComplete(t *testing.T) {
	texts := readTexts(t)
	for k, v := range texts["de"] {
		if v == "" || texts["en"][k] == "" {
			t.Errorf("key %s: de %q, en %q", k, v, texts["en"][k])
		}
	}
	for k := range texts["en"] {
		if texts["de"][k] == "" {
			t.Errorf("key %s missing in de", k)
		}
	}
}

// checkUI: the pages, the add_device entry and the actions are declared,
// all admin-only, and the page script exists.
func checkUI(t *testing.T, manifest string) {
	t.Helper()
	for _, want := range []string{
		"id: psn", "element: psn-page", "id: add", "element: psn-add-page", "script: ui/psn-page.js",
		"add_device:", "page: add", "mdi:sony-playstation",
		"title: {de: PlayStation-Network-Konto hinzufügen, en: Add a PlayStation Network account}",
	} {
		if !strings.Contains(manifest, want) {
			t.Errorf("manifest lacks %q", want)
		}
	}
	if n := strings.Count(manifest, "min: admin"); n != 8 { // 2 pages + 6 actions
		t.Errorf("%d admin-only entries, want 8", n)
	}
	for _, bad := range []string{"min: control", "min: view"} {
		if strings.Contains(manifest, bad) {
			t.Errorf("manifest has %q", bad)
		}
	}
	for _, a := range []string{"status", "list", "add", "remove", "friends", "set_friends"} {
		if !strings.Contains(manifest, "{id: "+a+", min: admin}") {
			t.Errorf("action %s missing or not admin-only", a)
		}
	}
	if _, err := os.Stat(filepath.Join("plugin", "ui", "psn-page.js")); err != nil {
		t.Error(err)
	}
}

// Every text key the page uses exists in both languages.
func TestPageTextsExist(t *testing.T) {
	js, err := os.ReadFile(filepath.Join("plugin", "ui", "psn-page.js"))
	if err != nil {
		t.Fatal(err)
	}
	keys := regexp.MustCompile(`'(psn\.(?:ui|add|val|err)\.[a-z0-9_.]+)'`).FindAllStringSubmatch(string(js), -1)
	if len(keys) < 25 {
		t.Fatalf("found only %d keys", len(keys))
	}
	for lang, tx := range readTexts(t) {
		for _, k := range keys {
			if tx[k[1]] == "" {
				t.Errorf("%s: no text for %s", lang, k[1])
			}
		}
	}
	for _, k := range []string{"err.gesture_required", "err.rate_limited", "err.open_failed", "add.open"} {
		for lang, tx := range readTexts(t) {
			if tx["psn."+k] == "" {
				t.Errorf("%s: psn.%s missing", lang, k)
			}
		}
	}
	for _, k := range []string{"status.ok", "status.unknown", "status.error", "status.login_required"} {
		for lang, tx := range readTexts(t) {
			if tx["psn.ui."+k] == "" {
				t.Errorf("%s: %s missing", lang, k)
			}
		}
	}
}

// The page runs in a sandboxed iframe (allow-scripts only, opaque origin):
// no form submit, no window.top, no fetch except the guarded text fallback.
func TestPageWorksInSandbox(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("plugin", "ui", "psn-page.js"))
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, bad := range []string{"createElement('form'", "el('form'", "addEventListener('submit'", "window.top", "window.parent", "parent.", "XMLHttpRequest", "localStorage", "document.cookie"} {
		if strings.Contains(js, bad) {
			t.Errorf("page uses %q, which does not work in the sandbox", bad)
		}
	}
	if n := strings.Count(js, "fetch("); n != 1 || !strings.Contains(js, "window.origin === 'null'") {
		t.Errorf("%d fetch calls, the only one must be the text fallback guarded against the sandbox", n)
	}
	if !strings.Contains(js, "window.smarthome.t") || strings.Index(js, "window.smarthome.t") > strings.Index(js, "texts[key]") {
		t.Error("window.smarthome.t must be asked before the fallback texts")
	}
	if !strings.Contains(js, "type: 'button'") || !strings.Contains(js, "ev.key === 'Enter'") {
		t.Error("buttons must be type=button and Enter handled by hand")
	}
	if !strings.Contains(js, "window.smarthome.openExternal") || strings.Contains(js, "target: '_blank'") || strings.Contains(js, "el('a'") {
		t.Error("external links must be buttons calling window.smarthome.openExternal, not <a target=_blank>")
	}
	for _, call := range regexp.MustCompile(`call\('(\w+)'`).FindAllStringSubmatch(js, -1) {
		switch call[1] {
		case "list", "add", "remove", "friends", "set_friends":
		default:
			t.Errorf("page calls action %q", call[1])
		}
	}
}

// Every text the page shows has a key in both files, and no stale keys remain.
func TestPageTextKeysBothWays(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("plugin", "ui", "psn-page.js"))
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for _, m := range regexp.MustCompile(`'(psn\.(?:ui|add|val|err)\.[a-z0-9_.]+)'`).FindAllStringSubmatch(string(b), -1) {
		used[m[1]] = true
	}
	for lang, tx := range readTexts(t) {
		for k := range used {
			if tx[k] == "" {
				t.Errorf("%s: no text for %s", lang, k)
			}
		}
		for k := range tx {
			dynamic := strings.HasPrefix(k, "psn.err.") || strings.HasPrefix(k, "psn.ui.status.") || strings.HasPrefix(k, "psn.config.")
			if !used[k] && !dynamic {
				t.Errorf("%s: key %s is not used by the page", lang, k)
			}
		}
	}
}

// The NPSSO value is secret: the page keeps it out of logs and storage.
func TestPageDoesNotLeakNPSSO(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("plugin", "ui", "psn-page.js"))
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, bad := range []string{"console.", "sessionStorage", "indexedDB", "location.href", "document.write"} {
		if strings.Contains(js, bad) {
			t.Errorf("page uses %q", bad)
		}
	}
	if !strings.Contains(js, "type: 'password'") || !strings.Contains(js, "this.value = ''") {
		t.Error("the NPSSO field must be a password field and cleared after the sign-in")
	}
}
