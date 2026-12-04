# HSP-PlayStation-Network

PlayStation-Network-Plugin für HomeSphere. Es zeigt dein PSN-Konto (und optional ausgewählte Freunde) als Geräte: **Online-Status, aktuelles Spiel,
Plattform, zuletzt online** und beim eigenen Konto **Trophäen-Level, Fortschritt und Trophäenzahlen**. Plugin-ID: `psn`.

> **Inoffizielle Schnittstelle.** Sony bietet keine öffentliche API für diese Daten an. Das Plugin nutzt dieselben Web-Endpunkte wie die
> PlayStation-App; sie sind nicht dokumentiert und können sich jederzeit ändern oder wegfallen. Ein Verstoß gegen Sonys Nutzungsbedingungen
> ist nicht auszuschließen: Nutzung auf eigene Verantwortung. Das Plugin ist nicht von Sony.

> **Ungetestet gegen das echte PlayStation Network.** Alle Tests laufen gegen Fakes auf Loopback. Endpunkte, Antwortformate und
> OAuth-Ablauf stammen aus dem öffentlichen Quelltext der MIT-lizenzierten Bibliothek
> [achievements-app/psn-api](https://github.com/achievements-app/psn-api) (nur gelesen, der Code hier ist neu geschrieben). Rückmeldungen sind willkommen.

## Was es kann

| In HomeSphere | Art | Wo |
|---|---|---|
| **Online** | Binärsensor (Anzeige „anwesend/abwesend“) | Konto und Freunde |
| **Aktuelles Spiel** | Sensor (Text; leer = kein Spiel) | Konto und Freunde |
| **Plattform** | Sensor (`PS5`, `PS4`, …) | Konto und Freunde |
| **Zuletzt online** | Sensor, Zeitpunkt | Konto und Freunde |
| **Trophäen-Level**, **Fortschritt zum nächsten Level** (%) | Sensoren | nur eigenes Konto |
| **Bronze-, Silber-, Gold-, Platin-Trophäen** | Sensoren (steigend) | nur eigenes Konto |

Ein Gerät je Konto (bis 10) und je ausgewähltem Freund (bis 30 je Konto; ein Freund, den mehrere Konten wählen, ist ein Gerät). Texte in Systemsprache (Deutsch/Englisch).
Es gibt keine Steuerung, nur Sensoren.

## Einrichtung über „Gerät hinzufügen“

1. Im Browser bei PlayStation anmelden (account.sony.com).
2. <https://ca.account.sony.com/api/v1/ssocookie> öffnen und den Wert hinter `npsso` (64 Zeichen) kopieren. Im Dialog öffnet die Schaltfläche „Seite öffnen“ die Adresse nach Rückfrage in einem neuen Tab (Sandbox-Rahmen); die Adresse steht zusätzlich als Text zum Kopieren da.
3. In HomeSphere „Gerät hinzufügen“ → „PlayStation-Network-Konto hinzufügen“, Wert einfügen, „Anmelden“.
4. Freunde: Verwaltung → Plugins → PlayStation Network → „Freunde auswählen“. Die Freundesliste wird aus dem Konto geladen (nichts abtippen), höchstens 30 sind wählbar.

Das **Passwort wird nie abgefragt**. Der NPSSO-Wert wird nur für die Anmeldung gegen Sony benutzt und danach verworfen (nicht gespeichert, nicht
geloggt, nicht zurückgegeben). Gespeichert wird nur das **Refresh-Token** in `accounts.json` im Datenverzeichnis des Plugins (Rechte 0600, atomar
geschrieben); Access-Tokens bleiben im Speicher. Das Plugin erneuert das Access-Token vor Ablauf und ersetzt das Refresh-Token, sobald Sony ein
neues liefert (so bleibt es etwa zwei Monate nach der letzten Nutzung gültig). Läuft die Anmeldung trotzdem ab (Plugin lange aus, Passwortänderung),
stehen die Werte „nicht verfügbar“ mit Grund, es gibt **eine** Warnung im Log, und das Konto wird über „Gerät hinzufügen“ mit einem frischen
NPSSO-Wert erneut angemeldet (Name und Freundesauswahl bleiben).

## Verhalten

- Abfrage alle 60 s (einstellbar 30–3600 s); Trophäen nur alle 5 Minuten. Sonys Limits sind unbekannt: bei HTTP 429 pausiert das Plugin für die
  `Retry-After`-Zeit (Standard 5 min) und behält die letzten Werte; bei Fehlern wird das Intervall verdoppelt (höchstens 10 min).
- Nicht erreichbar → Werte „nicht verfügbar“ (Grund `no_response`), eine Warnung je Zustandswechsel, Meldung bei Wiederkehr.
- Freunde, die ihren Status nicht teilen, stehen „nicht verfügbar“ (Freigabe fehlt).
- Alle Anfragen mit Zeitlimit (15 s), Antwortgrenze 4 MiB, TLS-Prüfung an, keine Weiterleitungen.

## Bewusst nicht enthalten

Spiele- und Trophäenlisten je Titel, Nachrichten, Freundschaftsanfragen, Fernsteuerung der Konsole.

## Was geprüft ist und was nur angenommen

Geprüft (Tests gegen Fakes): NPSSO-Austausch (Cookie, Code, Tokens), Refresh inkl. Rotation und Persistenz, Erneuerung bei 401, abgelaufene
Anmeldung, Fehlerpfade (400/401/403/404/429/5xx, Netz weg), Backoff, Retry-After, Presence-/Trophäen-/Freunde-Parsing, Freundesliste seitenweise,
Auswahl und Deduplizierung über Konten, Geheimnisse nie in Logs/Zuständen/Antworten, Speicher (0600, atomar), Seite im Sandbox-iframe.

**Nur angenommen:** dass die Endpunkte (`m.np.playstation.com/api/userProfile/v1/internal/users/…`, `…/trophy/v1/users/me/trophySummary`,
`ca.account.sony.com/api/authz/v3/oauth/…`) heute so antworten wie in der Bibliothek beschrieben; dass `me` bei Freundesliste, Profil und
Trophäen akzeptiert wird; die Lebensdauer des Refresh-Tokens; wie streng Sony Abfragen begrenzt; ob Freunde ohne Freigabe 403 oder „offline“ liefern.

## Docker

Das Plugin braucht nur ausgehendes HTTPS (kein Host-Netzwerk, keine Suche im LAN).

## Installation

Verwaltung → Erweiterungen → Plugins → **Von GitHub installieren** (Repository `HSP-PlayStation-Network`, Release mit Tag `v<Version>`). Lokal:
`make build`, `make check SMARTHOME=<Pfad zu smarthome>`, `make package`.

## Entwicklung

`go vet ./...`, `CGO_ENABLED=0 go test ./...`, `node --check plugin/ui/psn-page.js`. Das SDK kommt über `go.work` (`replace`) aus dem HomeSphere-Repo.

## Logo

Das Logo (`plugin/ui/logo.svg`) stammt von [Simple Icons](https://simpleicons.org) (CC0). Die Marke gehört ihrem jeweiligen Inhaber; die Nutzung des Logos bedeutet keine Verbindung zum Inhaber.
