package main

// Client of the unofficial PlayStation Network web API (the endpoints the
// PlayStation app uses). Nothing here is documented by Sony and may change
// without notice; see README.md.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	defaultAuthBase = "https://ca.account.sony.com/api/authz/v3/oauth"
	defaultAPIBase  = "https://m.np.playstation.com/api"

	// The public OAuth client of the PlayStation app (the same one every
	// unofficial library uses); it identifies the app, it is not a secret of
	// the user.
	oauthClientID     = "09515159-7237-4370-9b40-3806e67c0891"
	oauthBasicAuth    = "Basic MDk1MTUxNTktNzIzNy00MzcwLTliNDAtMzgwNmU2N2MwODkxOnVjUGprYTV0bnRCMktxc1A="
	oauthRedirectURI  = "com.scee.psxandroid.scecompcall://redirect"
	oauthScope        = "psn:mobile.v2.core psn:clientapp"
	requestTimeout    = 15 * time.Second
	maxResponseBytes  = 4 << 20
	maxTokenLen       = 8192
	defaultRetryAfter = 5 * time.Minute
	maxRetryAfter     = 30 * time.Minute
)

// errKind classifies what went wrong, independent of the response text.
type errKind int

const (
	kindNetwork   errKind = iota // no answer (DNS, connect, timeout)
	kindAuth                     // credentials rejected (NPSSO, refresh token, access token)
	kindRate                     // HTTP 429
	kindForbidden                // the data is private (friend list, presence)
	kindNotFound                 // HTTP 404
	kindServer                   // anything else
)

// apiError never carries a response body or a request value: it ends up in
// logs and action errors.
type apiError struct {
	Kind       errKind
	Status     int
	RetryAfter time.Duration
	Msg        string
}

func (e *apiError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("%s (HTTP %d)", e.Msg, e.Status)
	}
	return e.Msg
}

func kindOf(err error) (errKind, bool) {
	var e *apiError
	if errors.As(err, &e) {
		return e.Kind, true
	}
	return kindServer, false
}

func isKind(err error, k errKind) bool {
	got, ok := kindOf(err)
	return ok && got == k
}

// apiClient talks to Sony. The base URLs are fields so tests can point it at
// a loopback server.
type apiClient struct {
	http     *http.Client
	authBase string
	apiBase  string
}

func newAPIClient() *apiClient {
	return &apiClient{
		http: &http.Client{
			Timeout: requestTimeout,
			// Never follow a redirect: the NPSSO exchange needs the Location
			// header itself, and credentials must not travel to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		authBase: defaultAuthBase,
		apiBase:  defaultAPIBase,
	}
}

// tokenSet is what the token endpoint returns. Access token: memory only.
type tokenSet struct {
	Access         string
	AccessExpires  time.Time
	Refresh        string
	RefreshExpires time.Time
}

var npssoRE = regexp.MustCompile(`^[A-Za-z0-9]{20,128}$`)

// normalizeNPSSO accepts the bare value or the JSON the ssocookie page shows
// ({"npsso":"..."}), with stray quotes and blanks.
func normalizeNPSSO(in string) (string, bool) {
	s := strings.TrimSpace(in)
	if strings.HasPrefix(s, "{") {
		var j struct {
			NPSSO string `json:"npsso"`
		}
		if json.Unmarshal([]byte(s), &j) != nil {
			return "", false
		}
		s = j.NPSSO
	}
	s = strings.Trim(strings.TrimSpace(s), `"'`)
	if !npssoRE.MatchString(s) {
		return "", false
	}
	return s, true
}

func statusError(resp *http.Response, what string) error {
	e := &apiError{Status: resp.StatusCode, Msg: what + " failed"}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || (resp.StatusCode == http.StatusBadRequest && what != "request"):
		e.Kind = kindAuth
	case resp.StatusCode == http.StatusForbidden:
		e.Kind = kindForbidden
	case resp.StatusCode == http.StatusNotFound:
		e.Kind = kindNotFound
	case resp.StatusCode == http.StatusTooManyRequests:
		e.Kind = kindRate
		e.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
	default:
		e.Kind = kindServer
	}
	return e
}

func parseRetryAfter(v string) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return defaultRetryAfter
	}
	d := time.Duration(n) * time.Second
	if d > maxRetryAfter {
		d = maxRetryAfter
	}
	return d
}

func (c *apiClient) do(req *http.Request) (*http.Response, []byte, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		// The error text of net/http contains the URL; the URL carries no
		// secret here, but keep the text generic anyway.
		return nil, nil, &apiError{Kind: kindNetwork, Msg: "connection to the PlayStation Network failed"}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, nil, &apiError{Kind: kindNetwork, Msg: "reading the answer of the PlayStation Network failed"}
	}
	return resp, body, nil
}

// exchangeNPSSO turns the NPSSO cookie value into an authorization code. The
// cookie only goes to the authorize endpoint, never anywhere else.
func (c *apiClient) exchangeNPSSO(ctx context.Context, npsso string) (string, error) {
	q := url.Values{
		"access_type":   {"offline"},
		"client_id":     {oauthClientID},
		"redirect_uri":  {oauthRedirectURI},
		"response_type": {"code"},
		"scope":         {oauthScope},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.authBase+"/authorize?"+q.Encode(), nil)
	if err != nil {
		return "", &apiError{Kind: kindServer, Msg: "building the request failed"}
	}
	req.Header.Set("Cookie", "npsso="+npsso)
	resp, _, err := c.do(req)
	if err != nil {
		return "", err
	}
	loc := resp.Header.Get("Location")
	if loc == "" || !strings.Contains(loc, "code=") {
		return "", &apiError{Kind: kindAuth, Status: resp.StatusCode, Msg: "the NPSSO value was not accepted"}
	}
	u, err := url.Parse(loc)
	code := ""
	if err == nil {
		code = u.Query().Get("code")
	}
	if code == "" {
		return "", &apiError{Kind: kindAuth, Status: resp.StatusCode, Msg: "the NPSSO value was not accepted"}
	}
	return code, nil
}

// exchangeCode trades the authorization code for the tokens.
func (c *apiClient) exchangeCode(ctx context.Context, code string, now time.Time) (tokenSet, error) {
	return c.token(ctx, now, url.Values{
		"code":         {code},
		"redirect_uri": {oauthRedirectURI},
		"grant_type":   {"authorization_code"},
		"token_format": {"jwt"},
	})
}

// refresh trades a refresh token for new tokens (the answer normally carries
// a new refresh token, valid again for about two months).
func (c *apiClient) refresh(ctx context.Context, refresh string, now time.Time) (tokenSet, error) {
	return c.token(ctx, now, url.Values{
		"refresh_token": {refresh},
		"grant_type":    {"refresh_token"},
		"token_format":  {"jwt"},
		"scope":         {oauthScope},
	})
}

func (c *apiClient) token(ctx context.Context, now time.Time, form url.Values) (tokenSet, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.authBase+"/token", strings.NewReader(form.Encode()))
	if err != nil {
		return tokenSet{}, &apiError{Kind: kindServer, Msg: "building the request failed"}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", oauthBasicAuth)
	resp, body, err := c.do(req)
	if err != nil {
		return tokenSet{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return tokenSet{}, statusError(resp, "token request")
	}
	var raw struct {
		AccessToken      string `json:"access_token"`
		ExpiresIn        int64  `json:"expires_in"`
		RefreshToken     string `json:"refresh_token"`
		RefreshExpiresIn int64  `json:"refresh_token_expires_in"`
	}
	if json.Unmarshal(body, &raw) != nil || raw.AccessToken == "" || len(raw.AccessToken) > maxTokenLen || len(raw.RefreshToken) > maxTokenLen {
		return tokenSet{}, &apiError{Kind: kindServer, Msg: "unexpected token answer"}
	}
	ts := tokenSet{Access: raw.AccessToken, Refresh: raw.RefreshToken}
	exp := raw.ExpiresIn
	if exp <= 0 || exp > 24*3600 {
		exp = 3600
	}
	ts.AccessExpires = now.Add(time.Duration(exp) * time.Second)
	if raw.RefreshToken != "" {
		rexp := raw.RefreshExpiresIn
		if rexp <= 0 || rexp > 365*24*3600 {
			rexp = 60 * 24 * 3600
		}
		ts.RefreshExpires = now.Add(time.Duration(rexp) * time.Second)
	}
	return ts, nil
}

var accountIDRE = regexp.MustCompile(`^[0-9]{1,24}$`)

func validAccountID(id string) bool { return accountIDRE.MatchString(id) }

// get calls an API path with the access token and decodes the JSON answer.
func (c *apiClient) get(ctx context.Context, access, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiBase+path, nil)
	if err != nil {
		return &apiError{Kind: kindServer, Msg: "building the request failed"}
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Accept", "application/json")
	resp, body, err := c.do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return statusError(resp, "request")
	}
	// Sony reports some failures as 200 with {"error": {...}}.
	var probe struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &probe) == nil && probe.Error != nil {
		kind := kindServer
		if strings.Contains(strings.ToLower(probe.Error.Message), "access control") {
			kind = kindForbidden
		}
		return &apiError{Kind: kind, Status: resp.StatusCode, Msg: "the PlayStation Network refused the request"}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return &apiError{Kind: kindServer, Status: resp.StatusCode, Msg: "unexpected answer"}
	}
	return nil
}

// flexInt reads a JSON number or a numeric string.
type flexInt int

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		return nil
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*f = flexInt(n)
	return nil
}

// trophies is the trophy summary of an account.
type trophies struct {
	AccountID string
	Level     int
	Progress  int
	Bronze    int
	Silver    int
	Gold      int
	Platinum  int
}

func (c *apiClient) trophySummary(ctx context.Context, access string) (trophies, error) {
	var raw struct {
		AccountID      string  `json:"accountId"`
		TrophyLevel    flexInt `json:"trophyLevel"`
		Progress       flexInt `json:"progress"`
		EarnedTrophies struct {
			Bronze   flexInt `json:"bronze"`
			Silver   flexInt `json:"silver"`
			Gold     flexInt `json:"gold"`
			Platinum flexInt `json:"platinum"`
		} `json:"earnedTrophies"`
	}
	if err := c.get(ctx, access, "/trophy/v1/users/me/trophySummary", &raw); err != nil {
		return trophies{}, err
	}
	return trophies{AccountID: raw.AccountID, Level: int(raw.TrophyLevel), Progress: int(raw.Progress),
		Bronze: int(raw.EarnedTrophies.Bronze), Silver: int(raw.EarnedTrophies.Silver),
		Gold: int(raw.EarnedTrophies.Gold), Platinum: int(raw.EarnedTrophies.Platinum)}, nil
}

// idPath is the path segment for an account ID or "me"; anything else is a
// programming error and never reaches the network.
func idPath(id string) (string, error) {
	if id == "me" || validAccountID(id) {
		return id, nil
	}
	return "", &apiError{Kind: kindServer, Msg: "invalid account id"}
}

// onlineID is the PSN name (online ID) of an account.
func (c *apiClient) onlineID(ctx context.Context, access, id string) (string, error) {
	p, err := idPath(id)
	if err != nil {
		return "", err
	}
	var raw struct {
		OnlineID string `json:"onlineId"`
	}
	if err := c.get(ctx, access, "/userProfile/v1/internal/users/"+p+"/profiles", &raw); err != nil {
		return "", err
	}
	return raw.OnlineID, nil
}

// presence is what is known about whether and where an account plays.
type presence struct {
	Online     bool
	Platform   string // "PS5", "PS4", "" if unknown
	Game       string // title of the running game, "" for none
	LastOnline time.Time
}

func (c *apiClient) presence(ctx context.Context, access, id string) (presence, error) {
	p, err := idPath(id)
	if err != nil {
		return presence{}, err
	}
	var raw struct {
		Basic struct {
			Availability string `json:"availability"`
			OnlineStatus string `json:"onlineStatus"`
			Platform     string `json:"platform"`
			LastOnline   string `json:"lastOnlineDate"`
			Primary      struct {
				OnlineStatus string `json:"onlineStatus"`
				Platform     string `json:"platform"`
				LastOnline   string `json:"lastOnlineDate"`
			} `json:"primaryPlatformInfo"`
			Games []struct {
				Title string `json:"titleName"`
			} `json:"gameTitleInfoList"`
		} `json:"basicPresence"`
	}
	if err := c.get(ctx, access, "/userProfile/v1/internal/users/"+p+"/basicPresences?type=primary", &raw); err != nil {
		return presence{}, err
	}
	b := raw.Basic
	status := b.Primary.OnlineStatus
	if status == "" {
		status = b.OnlineStatus
	}
	pr := presence{Online: strings.EqualFold(status, "online")}
	platform := b.Primary.Platform
	if platform == "" {
		platform = b.Platform
	}
	pr.Platform = strings.ToUpper(strings.TrimSpace(platform))
	last := b.Primary.LastOnline
	if last == "" {
		last = b.LastOnline
	}
	if t, err := time.Parse(time.RFC3339, last); err == nil {
		pr.LastOnline = t.UTC()
	}
	if pr.Online && len(b.Games) > 0 {
		pr.Game = strings.TrimSpace(b.Games[0].Title)
	}
	return pr, nil
}

// friendPage is one page of the friend list (account IDs only).
type friendPage struct {
	IDs        []string
	Total      int
	NextOffset int // -1: no further page
}

func (c *apiClient) friends(ctx context.Context, access string, limit, offset int) (friendPage, error) {
	var raw struct {
		Friends    []string `json:"friends"`
		Total      int      `json:"totalItemCount"`
		NextOffset *int     `json:"nextOffset"`
	}
	path := fmt.Sprintf("/userProfile/v1/internal/users/me/friends?limit=%d&offset=%d", limit, offset)
	if err := c.get(ctx, access, path, &raw); err != nil {
		return friendPage{}, err
	}
	pg := friendPage{Total: raw.Total, NextOffset: -1}
	for _, id := range raw.Friends {
		if validAccountID(id) {
			pg.IDs = append(pg.IDs, id)
		}
	}
	switch {
	case raw.NextOffset != nil && *raw.NextOffset > offset:
		pg.NextOffset = *raw.NextOffset
	case raw.NextOffset == nil && len(raw.Friends) >= limit && offset+len(raw.Friends) < raw.Total:
		pg.NextOffset = offset + len(raw.Friends)
	}
	return pg, nil
}
