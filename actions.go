package main

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

const (
	friendsPageSize = 25 // profile lookups per page must fit the 10 s answer time
	profileParallel = 5
	maxFriendPages  = 40
	maxNameCache    = 5000
)

func errCode(code, msg string) error { return pluginsdk.Errorf(code, "%s", msg) }

// decodeStrict reads an object and rejects unknown fields.
func decodeStrict(payload json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	if len(bytes.TrimSpace(payload)) == 0 || dec.Decode(v) != nil {
		return errCode("invalid_args", "payload has the wrong shape")
	}
	return nil
}

// apiErr turns an API error into a plugin error with a code the page
// translates; no response text and no secret goes into it.
func apiErr(err error) error {
	k, ok := kindOf(err)
	if !ok {
		return errCode("psn_error", "unexpected error")
	}
	switch k {
	case kindNetwork:
		return errCode("network_error", "the PlayStation Network is not reachable")
	case kindRate:
		return errCode("rate_limited", "the PlayStation Network asks for fewer requests")
	case kindForbidden:
		return errCode("friends_hidden", "the data is private")
	case kindAuth:
		return errCode("login_required", "the sign-in expired")
	}
	return errCode("psn_error", "the PlayStation Network answered unexpectedly")
}

// Action implements the UI actions (all admin-only, see plugin.yaml):
// status, list, add, remove, friends, set_friends.
func (h *handler) Action(ctx context.Context, action string, payload json.RawMessage) (json.RawMessage, error) {
	var (
		res any
		err error
	)
	switch action {
	case "status":
		res = h.actionStatus()
	case "list":
		res = h.actionList()
	case "add":
		res, err = h.actionAdd(ctx, payload)
	case "remove":
		res, err = h.actionRemove(payload)
	case "friends":
		res, err = h.actionFriends(ctx, payload)
	case "set_friends":
		res, err = h.actionSetFriends(payload)
	default:
		return nil, pluginsdk.Errorf("unknown_action", "unknown action %q", action)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(res)
}

func (h *handler) actionStatus() any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return map[string]any{"accounts": len(h.accounts), "poll_seconds": h.cfg.PollSeconds}
}

type accountItem struct {
	AccountID string `json:"account_id"`
	Name      string `json:"name"`
	Status    string `json:"status"` // unknown, ok, login_required, error
	Friends   int    `json:"friends"`
}

func (h *handler) actionList() any {
	h.mu.Lock()
	defer h.mu.Unlock()
	items := make([]accountItem, 0, len(h.accounts))
	for _, a := range h.accounts {
		items = append(items, accountItem{AccountID: a.rec.AccountID, Name: a.rec.Name, Status: a.status, Friends: len(a.rec.Friends)})
	}
	sort.Slice(items, func(i, j int) bool {
		a, b := strings.ToLower(items[i].Name), strings.ToLower(items[j].Name)
		if a != b {
			return a < b
		}
		return items[i].AccountID < items[j].AccountID
	})
	return map[string]any{"accounts": items, "max_friends": maxTrackedFriends}
}

// actionAdd signs an account in with the NPSSO cookie value. The value is used
// for this call only: it is neither stored, nor logged, nor part of an answer.
func (h *handler) actionAdd(ctx context.Context, payload json.RawMessage) (any, error) {
	var in struct {
		NPSSO string `json:"npsso"`
	}
	if err := decodeStrict(payload, &in); err != nil {
		return nil, err
	}
	npsso, ok := normalizeNPSSO(in.NPSSO)
	if !ok {
		return nil, errCode("invalid_npsso", "the NPSSO value is not valid")
	}
	h.addMu.Lock()
	defer h.addMu.Unlock()
	api := h.client()
	now := h.clock()
	code, err := api.exchangeNPSSO(ctx, npsso)
	if err != nil {
		return nil, mapAddErr(err)
	}
	ts, err := api.exchangeCode(ctx, code, now)
	if err != nil {
		return nil, mapAddErr(err)
	}
	if ts.Refresh == "" {
		return nil, errCode("psn_error", "no refresh token received")
	}
	tr, err := api.trophySummary(ctx, ts.Access)
	if err != nil {
		return nil, mapAddErr(err)
	}
	if !validAccountID(tr.AccountID) {
		return nil, errCode("account_lookup_failed", "the account could not be identified")
	}
	name := ""
	if n, err := api.onlineID(ctx, ts.Access, "me"); err == nil {
		name, _ = cleanName(n)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	existing := h.accounts[tr.AccountID]
	if existing == nil && len(h.accounts) >= maxAccounts {
		return nil, errCode("too_many", "too many accounts")
	}
	if name == "" {
		if existing != nil {
			name = existing.rec.Name
		} else {
			name = "PlayStation " + tr.AccountID[max(0, len(tr.AccountID)-4):]
		}
	}
	rec := account{AccountID: tr.AccountID, Name: name, RefreshToken: ts.Refresh, RefreshExpires: ts.RefreshExpires}
	a := &acct{rec: rec, access: ts.Access, accessExp: ts.AccessExpires, status: "unknown", next: now,
		nextTrophy: now.Add(trophyEvery), tr: &tr, nameChecked: name != ""}
	if existing != nil {
		a.rec.Friends = existing.rec.Friends
	}
	h.accounts[tr.AccountID] = a
	if err := h.persistLocked(); err != nil {
		if existing != nil {
			h.accounts[tr.AccountID] = existing
		} else {
			delete(h.accounts, tr.AccountID)
		}
		h.out.Logf("warn", "saving the account failed: %v", err)
		return nil, errCode("storage_failed", "saving failed")
	}
	h.reconcile()
	h.emitOwn(a) // an account signed in again was unavailable until now
	h.out.Logf("info", "account %q signed in", name)
	return map[string]any{"account_id": rec.AccountID, "name": name, "updated": existing != nil}, nil
}

func mapAddErr(err error) error {
	if isKind(err, kindAuth) {
		return errCode("invalid_npsso", "the NPSSO value was not accepted")
	}
	return apiErr(err)
}

func (h *handler) actionRemove(payload json.RawMessage) (any, error) {
	var in struct {
		AccountID string `json:"account_id"`
	}
	if err := decodeStrict(payload, &in); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	a := h.accounts[in.AccountID]
	if a == nil {
		return nil, errCode("not_found", "account not found")
	}
	delete(h.accounts, in.AccountID)
	if err := h.persistLocked(); err != nil {
		h.accounts[in.AccountID] = a
		h.out.Logf("warn", "saving failed: %v", err)
		return nil, errCode("storage_failed", "saving failed")
	}
	h.reconcile()
	return map[string]any{"removed": true}, nil
}

type friendItem struct {
	AccountID string `json:"account_id"`
	Name      string `json:"name"`
	Tracked   bool   `json:"tracked"`
}

// actionFriends lists one page of the friends of an account with their PSN
// names; the page asks page after page (each page stays within the 10 s the
// core waits).
func (h *handler) actionFriends(ctx context.Context, payload json.RawMessage) (any, error) {
	var in struct {
		AccountID string `json:"account_id"`
		Offset    int    `json:"offset"`
	}
	if err := decodeStrict(payload, &in); err != nil {
		return nil, err
	}
	if in.Offset < 0 || in.Offset > maxFriendPages*friendsPageSize {
		return nil, errCode("invalid_args", "offset out of range")
	}
	h.mu.Lock()
	a := h.accounts[in.AccountID]
	h.mu.Unlock()
	if a == nil {
		return nil, errCode("not_found", "account not found")
	}
	var page friendPage
	err := h.withToken(ctx, a, func(access string) (err error) {
		page, err = h.client().friends(ctx, access, friendsPageSize, in.Offset)
		return err
	})
	if err != nil {
		return nil, apiErr(err)
	}
	tracked := map[string]string{}
	h.mu.Lock()
	for _, f := range a.rec.Friends {
		tracked[f.AccountID] = f.Name
	}
	names := make([]string, len(page.IDs))
	var missing []int
	for i, id := range page.IDs {
		if n, ok := h.names[id]; ok {
			names[i] = n
		} else if n, ok := tracked[id]; ok {
			names[i] = n
		} else {
			missing = append(missing, i)
		}
	}
	h.mu.Unlock()

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	sem := make(chan struct{}, profileParallel)
	for _, i := range missing {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			var n string
			err := h.withToken(ctx, a, func(access string) (err error) {
				n, err = h.client().onlineID(ctx, access, page.IDs[i])
				return err
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if isKind(err, kindRate) || isKind(err, kindNetwork) {
					if firstErr == nil {
						firstErr = err
					}
				}
				return
			}
			names[i], _ = cleanName(n)
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, apiErr(firstErr)
	}
	h.mu.Lock()
	if len(h.names)+len(missing) > maxNameCache {
		h.names = map[string]string{}
	}
	for _, i := range missing {
		if names[i] != "" {
			h.names[page.IDs[i]] = names[i]
		}
	}
	h.mu.Unlock()
	items := make([]friendItem, 0, len(page.IDs))
	for i, id := range page.IDs {
		name := names[i]
		if name == "" {
			name = id
		}
		_, isTracked := tracked[id]
		items = append(items, friendItem{AccountID: id, Name: name, Tracked: isTracked})
	}
	sort.Slice(items, func(i, j int) bool { return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name) })
	var next any
	if page.NextOffset >= 0 {
		next = page.NextOffset
	}
	return map[string]any{"friends": items, "next_offset": next, "total": page.Total, "max_friends": maxTrackedFriends}, nil
}

// actionSetFriends replaces the tracked friends of an account.
func (h *handler) actionSetFriends(payload json.RawMessage) (any, error) {
	var in struct {
		AccountID string      `json:"account_id"`
		Friends   []friendRef `json:"friends"`
	}
	if err := decodeStrict(payload, &in); err != nil {
		return nil, err
	}
	if len(in.Friends) > maxTrackedFriends {
		return nil, errCode("too_many_friends", "too many friends")
	}
	seen := map[string]bool{}
	var list []friendRef
	for _, f := range in.Friends {
		if !validAccountID(f.AccountID) || f.AccountID == in.AccountID || seen[f.AccountID] {
			return nil, errCode("invalid_args", "a friend entry is invalid")
		}
		seen[f.AccountID] = true
		n, ok := cleanName(f.Name)
		if !ok {
			return nil, errCode("invalid_args", "a friend name is invalid")
		}
		if n == "" {
			n = f.AccountID
		}
		list = append(list, friendRef{AccountID: f.AccountID, Name: n})
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := strings.ToLower(list[i].Name), strings.ToLower(list[j].Name)
		if a != b {
			return a < b
		}
		return list[i].AccountID < list[j].AccountID
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	a := h.accounts[in.AccountID]
	if a == nil {
		return nil, errCode("not_found", "account not found")
	}
	old := a.rec.Friends
	a.rec.Friends = list
	if err := h.persistLocked(); err != nil {
		a.rec.Friends = old
		h.out.Logf("warn", "saving failed: %v", err)
		return nil, errCode("storage_failed", "saving failed")
	}
	a.next = h.clock().Add(-time.Second) // poll soon, so new friends show a state
	h.reconcile()
	return map[string]any{"friends": len(list)}, nil
}
