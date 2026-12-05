package webui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"paintboard/internal/pb"
)

// DataDir returns the directory the store persists to.
func (s *Store) DataDir() string { return s.dir }

// TokenCount reports how many tokens are stored.
func (s *Store) TokenCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.order)
}

// TokenSummary is the admin view of one stored token.
type TokenSummary struct {
	ID      string `json:"id"`
	Masked  string `json:"masked"`
	Status  string `json:"status"`
	Added   int64  `json:"added"`
	Entries int    `json:"entries"`
	FromKey bool   `json:"from_key"`
}

// Tokens returns every stored token, oldest first.
func (s *Store) Tokens() []TokenSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]TokenSummary, 0, len(s.order))
	for _, id := range s.order {
		st := s.byID[id]
		entries := -1 // log not read yet; -1 tells the UI the count is unknown
		if st.loaded {
			entries = len(st.Entries)
		}
		out = append(out, TokenSummary{
			ID:      st.ID,
			Masked:  Masked(st.Secret),
			Status:  st.Status,
			Added:   st.Added.UnixMilli(),
			Entries: entries,
			FromKey: st.FromKey,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Added < out[j].Added })
	return out
}

// DeleteToken removes a token from the registry and its persisted log. The
// token's secret is returned so the caller can also drop it from the bot.
func (s *Store) DeleteToken(id string) ([16]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.byID[id]
	if !ok {
		return [16]byte{}, false
	}
	delete(s.byID, id)
	delete(s.byKey, st.Secret)
	delete(s.dirty, id)
	for i, v := range s.order {
		if v == id {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
	s.persistRegistryLocked()
	os.Remove(s.logsPath(id))
	return st.Secret, true
}

// DeleteInvalidKeyTokens removes every token that was obtained from an access
// key and has been rejected as invalid. Manually submitted or still queued
// tokens are kept. The removed secrets are returned so the caller can also drop
// them from the bot.
func (s *Store) DeleteInvalidKeyTokens() [][16]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	var removed [][16]byte
	keep := s.order[:0]
	for _, id := range s.order {
		st := s.byID[id]
		if st.FromKey && st.Status == "invalid" {
			delete(s.byID, id)
			delete(s.byKey, st.Secret)
			delete(s.dirty, id)
			removed = append(removed, st.Secret)
			continue
		}
		keep = append(keep, id)
	}
	if len(removed) == 0 {
		return nil
	}
	s.order = keep
	s.persistRegistryLocked()
	for _, secret := range removed {
		os.Remove(s.logsPath(tokenID(secret)))
	}
	return removed
}

// DeleteKey removes a stored access key.
func (s *Store) DeleteKey(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.keys {
		if s.keys[i].Key != key {
			continue
		}
		s.keys = append(s.keys[:i], s.keys[i+1:]...)
		delete(s.keySeen, key)
		s.persistKeysLocked()
		return true
	}
	return false
}

// DeleteInvalidKeys removes every access key marked invalid. Tokens that were
// already obtained from those keys are kept, so the picture keeps being painted
// until the user submits a replacement key.
func (s *Store) DeleteInvalidKeys() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	keep := s.keys[:0]
	removed := 0
	for _, k := range s.keys {
		if k.Invalid {
			delete(s.keySeen, k.Key)
			removed++
			continue
		}
		keep = append(keep, k)
	}
	if removed == 0 {
		return 0
	}
	s.keys = keep
	s.persistKeysLocked()
	return removed
}

// KeyDetails returns the stored access keys including their full value. Only the
// admin API may expose this.
type KeyDetail struct {
	Key     string `json:"key"`
	UID     uint32 `json:"uid"`
	Added   int64  `json:"added"`
	Token   string `json:"token,omitempty"`
	Claimed int64  `json:"claimed,omitempty"`
	Invalid bool   `json:"invalid,omitempty"`
}

// KeyDetails lists every stored access key with its full value.
func (s *Store) KeyDetails() []KeyDetail {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]KeyDetail, 0, len(s.keys))
	for _, k := range s.keys {
		out = append(out, KeyDetail{Key: k.Key, UID: k.UID, Added: k.Added, Token: k.Token, Claimed: k.Claimed, Invalid: k.Invalid})
	}
	return out
}

// FindKey returns the stored access key entry for key.
func (s *Store) FindKey(key string) (AccessKey, bool) {
	key = strings.TrimSpace(key)
	if key == "" {
		return AccessKey{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range s.keys {
		if k.Key == key {
			return k, true
		}
	}
	return AccessKey{}, false
}

// KeyForToken returns the access key that produced token. The mapping is kept
// alongside each stored key, so it survives restarts.
func (s *Store) KeyForToken(token string) (AccessKey, bool) {
	token = strings.ToLower(strings.TrimSpace(token))
	if token == "" {
		return AccessKey{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range s.keys {
		if strings.ToLower(k.Token) == token {
			return k, true
		}
	}
	return AccessKey{}, false
}

// SavePolicy persists the runtime policy to the data directory.
func (s *Store) SavePolicy(p pb.Policy) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(s.dir, "policy.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadPolicy reads the persisted runtime policy. A missing file is not an
// error; the caller keeps its configured defaults.
func (s *Store) LoadPolicy() (pb.Policy, bool) {
	data, err := os.ReadFile(filepath.Join(s.dir, "policy.json"))
	if err != nil {
		return pb.Policy{}, false
	}
	var p pb.Policy
	if err := json.Unmarshal(data, &p); err != nil {
		return pb.Policy{}, false
	}
	return p, true
}

// placementState is the persisted picture offset.
type placementState struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// SavePlacement persists the picture offset so a restart can resume drawing in
// the same place instead of picking a new spot.
func (s *Store) SavePlacement(x, y int) error {
	b, err := json.Marshal(placementState{X: x, Y: y})
	if err != nil {
		return err
	}
	path := filepath.Join(s.dir, "placement.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadPlacement reads the persisted offset. A missing or malformed file
// reports false and the caller picks a fresh spot.
func (s *Store) LoadPlacement() (x, y int, ok bool) {
	data, err := os.ReadFile(filepath.Join(s.dir, "placement.json"))
	if err != nil {
		return 0, 0, false
	}
	var p placementState
	if err := json.Unmarshal(data, &p); err != nil {
		return 0, 0, false
	}
	if p.X < 0 || p.Y < 0 {
		return 0, 0, false
	}
	return p.X, p.Y, true
}
