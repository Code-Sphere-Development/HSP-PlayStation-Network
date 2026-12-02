package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// storeFile holds the accounts with their refresh tokens in the plugin's data
// directory (mode 0600). The NPSSO value and the access token are never
// stored; neither is the password of the PlayStation account (it is never
// asked for).
const storeFile = "accounts.json"

const (
	maxAccounts       = 10
	maxTrackedFriends = 30
	maxNameLen        = 64
)

type friendRef struct {
	AccountID string `json:"account_id"`
	Name      string `json:"name"`
}

type account struct {
	AccountID      string      `json:"account_id"`
	Name           string      `json:"name"`
	RefreshToken   string      `json:"refresh_token"`
	RefreshExpires time.Time   `json:"refresh_expires,omitempty"`
	Friends        []friendRef `json:"friends,omitempty"`
}

type storedFile struct {
	Version  int       `json:"version"`
	Accounts []account `json:"accounts"`
}

// cleanName trims a display name and rejects control characters.
func cleanName(n string) (string, bool) {
	n = strings.TrimSpace(n)
	if utf8.RuneCountInString(n) > maxNameLen {
		return "", false
	}
	for _, r := range n {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return n, true
}

func (a account) valid() error {
	if !validAccountID(a.AccountID) {
		return errors.New("account id is not valid")
	}
	if n, ok := cleanName(a.Name); !ok || n == "" {
		return errors.New("name is empty or invalid")
	}
	if a.RefreshToken == "" || len(a.RefreshToken) > maxTokenLen {
		return errors.New("refresh token is missing or too long")
	}
	if len(a.Friends) > maxTrackedFriends {
		return errors.New("too many friends")
	}
	seen := map[string]bool{}
	for _, f := range a.Friends {
		if !validAccountID(f.AccountID) || f.AccountID == a.AccountID || seen[f.AccountID] {
			return errors.New("a friend entry is invalid")
		}
		seen[f.AccountID] = true
		if n, ok := cleanName(f.Name); !ok || n == "" {
			return errors.New("a friend name is invalid")
		}
	}
	return nil
}

// store persists the accounts. A zero dir means no storage.
type store struct{ dir string }

func (s store) path() string { return filepath.Join(s.dir, storeFile) }

// load reads the accounts sorted by account ID. Errors never contain file
// contents (they hold tokens). An invalid entry is skipped and counted.
func (s store) load() (accounts []account, skipped int, err error) {
	if s.dir == "" {
		return nil, 0, nil
	}
	raw, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var f storedFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, 0, fmt.Errorf("%s is not valid JSON", storeFile)
	}
	seen := map[string]bool{}
	for _, a := range f.Accounts {
		if a.valid() != nil || seen[a.AccountID] {
			skipped++
			continue
		}
		seen[a.AccountID] = true
		accounts = append(accounts, a)
	}
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].AccountID < accounts[j].AccountID })
	return accounts, skipped, nil
}

// save writes the list atomically (temporary file, synced, renamed), 0600.
func (s store) save(accounts []account) error {
	if s.dir == "" {
		return errors.New("the plugin has no data directory")
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(storedFile{Version: 1, Accounts: accounts})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, storeFile+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path())
}
