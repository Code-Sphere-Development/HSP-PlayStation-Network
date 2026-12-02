package main

import "strings"

// defaultLocale is used when the core sends no or an unknown language.
const defaultLocale = "de"

// normalizeLocale reduces the system language sent by the core ("de", "en",
// perhaps "de-DE") to a supported one; anything else becomes "de".
func normalizeLocale(locale string) string {
	l := strings.ToLower(strings.TrimSpace(locale))
	if i := strings.IndexAny(l, "-_"); i > 0 {
		l = l[:i]
	}
	if l == "de" || l == "en" {
		return l
	}
	return defaultLocale
}

var textDE = map[string]string{
	"online":            "Online",
	"game":              "Aktuelles Spiel",
	"platform":          "Plattform",
	"last_online":       "Zuletzt online",
	"trophy_level":      "Trophäen-Level",
	"trophy_progress":   "Fortschritt zum nächsten Level",
	"trophies_bronze":   "Bronze-Trophäen",
	"trophies_silver":   "Silber-Trophäen",
	"trophies_gold":     "Gold-Trophäen",
	"trophies_platinum": "Platin-Trophäen",
	"no_game":           "Kein Spiel",
	"model_own":         "PlayStation Network Konto",
	"model_friend":      "PlayStation Network Freund",
	"reason_login":      "Anmeldung abgelaufen – das Konto über „Gerät hinzufügen“ erneut anmelden",
	"reason_private":    "Freigabe fehlt – der Freund teilt seinen Status nicht",
}

var textEN = map[string]string{
	"online":            "Online",
	"game":              "Current game",
	"platform":          "Platform",
	"last_online":       "Last online",
	"trophy_level":      "Trophy level",
	"trophy_progress":   "Progress to the next level",
	"trophies_bronze":   "Bronze trophies",
	"trophies_silver":   "Silver trophies",
	"trophies_gold":     "Gold trophies",
	"trophies_platinum": "Platinum trophies",
	"no_game":           "No game",
	"model_own":         "PlayStation Network account",
	"model_friend":      "PlayStation Network friend",
	"reason_login":      "Sign-in expired – sign the account in again via “Add device”",
	"reason_private":    "Not shared – the friend does not share their status",
}

// text returns the name with the given key in the locale (normalized here).
func text(locale, key string) string {
	if normalizeLocale(locale) == "en" {
		return textEN[key]
	}
	return textDE[key]
}
