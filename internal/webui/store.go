package webui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"paintboard/internal/pb"
)

const (
	// entryCap bounds how many records are kept per token (and on disk).
	// The log is a debugging aid, not a history, so a small window keeps the
	// per-token footprint low across a large token pool.
	entryCap = 100
)

// Entry is one bind or paint record for a token.
type Entry struct {
	Kind   string `json:"k"` // "bind" or "paint"
	At     int64  `json:"t"` // epoch milliseconds
	Slot   uint16 `json:"s"`
	Idx    uint32 `json:"i"`
	Color  uint32 `json:"c"`
	Status uint8  `json:"r"`
	Text   string `json:"x"`
	Value  uint32 `json:"v"`
	Tick   uint64 `json:"n"`
}

// TokenState is what the UI knows about one submitted token.
type TokenState struct {
	ID      string
	Secret  [16]byte
	Added   time.Time
	Status  string // queued, bound, invalid
	FromKey bool   // obtained by exchanging a Luogu access key
	Entries []Entry
	// loaded is set once Entries has been read from (or found absent on) disk.
	// Logs are loaded lazily: a pool with thousands of tokens would otherwise
	// keep every historical log in memory for the whole process lifetime.
	loaded bool
}

type tokenFile struct {
	Token   string `json:"token"`
	Added   int64  `json:"added"`
	FromKey bool   `json:"from_key,omitempty"`
}

// AccessKey is a submitted Luogu access key. It is kept so the paint token can
// be re-claimed when the official event starts enforcing access keys.
type AccessKey struct {
	Key     string `json:"key"`
	UID     uint32 `json:"uid"`
	Added   int64  `json:"added"`
	Token   string `json:"token,omitempty"` // paint token obtained from this key
	Claimed int64  `json:"claimed,omitempty"`
	// Invalid marks a key the official server rejected with BAD_ACCESS_KEY, or
	// that an admin marked by hand. Re-claims skip it until it is replaced.
	Invalid bool `json:"invalid,omitempty"`
}

// Store keeps submitted tokens, access keys and their recent paint logs,
// persisting them to a data directory. It is safe for concurrent use.
type Store struct {
	mu       sync.Mutex
	dir      string
	log      *log.Logger
	byID     map[string]*TokenState
	byKey    map[[16]byte]string
	order    []string
	keys     []AccessKey
	keySeen  map[string]bool
	dirty    map[string]bool
	w, h     int
	stats    pb.Stats
	hasStats bool
}

// NewStore loads previously submitted tokens and their logs from dir.
func NewStore(dir string, w, h int, logger *log.Logger) (*Store, error) {
	s := &Store{
		dir:     dir,
		log:     logger,
		byID:    make(map[string]*TokenState),
		byKey:   make(map[[16]byte]string),
		keySeen: make(map[string]bool),
		dirty:   make(map[string]bool),
		w:       w,
		h:       h,
	}
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o700); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(s.tokensPath())
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if len(data) > 0 {
		var list []tokenFile
		if err := json.Unmarshal(data, &list); err != nil {
			return nil, err
		}
		for _, item := range list {
			secret, err := parseToken(item.Token)
			if err != nil {
				continue
			}
			st := &TokenState{ID: tokenID(secret), Secret: secret, Added: time.UnixMilli(item.Added), Status: "queued", FromKey: item.FromKey}
			s.byID[st.ID] = st
			s.byKey[secret] = st.ID
			s.order = append(s.order, st.ID)
		}
	}
	if data, err := os.ReadFile(s.keysPath()); err == nil && len(data) > 0 {
		var list []AccessKey
		if err := json.Unmarshal(data, &list); err == nil {
			for _, k := range list {
				if k.Key == "" || s.keySeen[k.Key] {
					continue
				}
				s.keySeen[k.Key] = true
				s.keys = append(s.keys, k)
			}
		}
	}
	// Older registries did not record provenance. Recover it from the saved
	// key->token mappings so access-key tokens keep their priority after an
	// upgrade.
	changed := false
	for _, k := range s.keys {
		if k.Token == "" {
			continue
		}
		secret, err := parseToken(k.Token)
		if err != nil {
			continue
		}
		id, ok := s.byKey[secret]
		if !ok {
			continue
		}
		if st := s.byID[id]; !st.FromKey {
			st.FromKey = true
			changed = true
		}
	}
	if changed {
		s.persistRegistryLocked()
	}
	return s, nil
}

// PersistedToken is a stored token and whether it came from an access key.
type PersistedToken struct {
	Secret  [16]byte
	FromKey bool
}

// PersistedTokens returns the tokens that should be re-registered with the
// bot, access-key tokens first so a limited drawing pool favours them.
func (s *Store) PersistedTokens() []PersistedToken {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PersistedToken, 0, len(s.order))
	for _, id := range s.order {
		st := s.byID[id]
		if st.FromKey {
			out = append(out, PersistedToken{Secret: st.Secret, FromKey: true})
		}
	}
	for _, id := range s.order {
		st := s.byID[id]
		if !st.FromKey {
			out = append(out, PersistedToken{Secret: st.Secret})
		}
	}
	return out
}

// Persisted returns the token secrets in re-registration order.
func (s *Store) Persisted() [][16]byte {
	list := s.PersistedTokens()
	out := make([][16]byte, 0, len(list))
	for _, t := range list {
		out = append(out, t.Secret)
	}
	return out
}

// Exists reports whether the token was already submitted.
func (s *Store) Exists(secret [16]byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.byKey[secret]
	return ok
}

// AddKey records a submitted access key and persists the registry. It returns
// false when the same key was submitted before.
func (s *Store) AddKey(key string, uid uint32) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keySeen[key] {
		return false
	}
	s.keySeen[key] = true
	s.keys = append(s.keys, AccessKey{Key: key, UID: uid, Added: time.Now().UnixMilli()})
	s.persistKeysLocked()
	return true
}

// KeyCount reports how many distinct access keys were submitted.
func (s *Store) KeyCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.keys)
}

// Keys returns a copy of the stored access keys, oldest first.
func (s *Store) Keys() []AccessKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]AccessKey(nil), s.keys...)
}

// MarkKeyClaimed records the paint token obtained from an access key so a
// later restart knows the key was already exchanged.
func (s *Store) MarkKeyClaimed(key, token string) {
	key = strings.TrimSpace(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.keys {
		if s.keys[i].Key != key {
			continue
		}
		s.keys[i].Token = token
		s.keys[i].Claimed = time.Now().UnixMilli()
		s.keys[i].Invalid = false
		s.persistKeysLocked()
		return
	}
}

// SetKeyInvalid marks or clears the invalid flag of a stored access key. It
// returns false when the key is unknown.
func (s *Store) SetKeyInvalid(key string, invalid bool) bool {
	key = strings.TrimSpace(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.keys {
		if s.keys[i].Key != key {
			continue
		}
		if s.keys[i].Invalid == invalid {
			return true
		}
		s.keys[i].Invalid = invalid
		s.persistKeysLocked()
		return true
	}
	return false
}

// Add records a submitted token and persists the registry.
func (s *Store) Add(secret [16]byte) *TokenState {
	return s.AddWithSource(secret, false)
}

// AddWithSource records a submitted token and whether it was obtained with an
// access key. A token first added manually is upgraded when a key later maps to
// it.
func (s *Store) AddWithSource(secret [16]byte, fromKey bool) *TokenState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.byKey[secret]; ok {
		st := s.byID[id]
		if fromKey && !st.FromKey {
			st.FromKey = true
			s.persistRegistryLocked()
		}
		return st
	}
	st := &TokenState{ID: tokenID(secret), Secret: secret, Added: time.Now(), Status: "queued", FromKey: fromKey}
	s.byID[st.ID] = st
	s.byKey[secret] = st.ID
	s.order = append(s.order, st.ID)
	s.persistRegistryLocked()
	return st
}

// Lookup returns the token state, or nil when the token was never submitted.
func (s *Store) Lookup(id string) *TokenState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byID[id]
}

// Masked renders a token as "abcd…wxyz" using its hexadecimal form.
func Masked(secret [16]byte) string {
	h := hex.EncodeToString(secret[:])
	return h[:4] + "…" + h[len(h)-4:]
}

// MaskUID hides the middle digits of a Luogu UID for public listings, e.g.
// 123456 becomes "12**56". Very short UIDs keep at most one digit.
func MaskUID(uid uint32) string {
	s := strconv.FormatUint(uint64(uid), 10)
	keep := 2
	if len(s) <= 4 {
		keep = 1
	}
	if len(s) <= keep*2 {
		return strings.Repeat("*", len(s))
	}
	return s[:keep] + strings.Repeat("*", len(s)-keep*2) + s[len(s)-keep:]
}

// OnBind updates the binding status of a token.
func (s *Store) OnBind(ev pb.BindEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byKey[ev.Token]
	if !ok {
		return
	}
	st := s.byID[id]
	if ev.Status == pb.StatusOK {
		st.Status = "bound"
	} else {
		st.Status = "invalid"
	}
	s.pushLocked(st, Entry{
		Kind:   "bind",
		At:     time.Now().UnixMilli(),
		Slot:   ev.Slot,
		Status: ev.Status,
		Text:   pb.StatusName(ev.Status),
	})
}

// OnPaint appends a paint result to the token log.
func (s *Store) OnPaint(ev pb.PaintEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byKey[ev.Token]
	if !ok {
		return
	}
	s.pushLocked(s.byID[id], Entry{
		Kind:   "paint",
		At:     time.Now().UnixMilli(),
		Slot:   ev.Slot,
		Idx:    ev.Idx,
		Color:  ev.Color,
		Status: ev.Status,
		Text:   pb.StatusName(ev.Status),
		Value:  ev.Value,
		Tick:   ev.Tick,
	})
}

// SetStats keeps the latest bot statistics for the status bar.
func (s *Store) SetStats(st pb.Stats) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats = st
	s.hasStats = true
}

// Stats returns the latest bot statistics (zero value until the first report).
func (s *Store) Stats() (pb.Stats, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats, s.hasStats
}

// Snapshot returns the token state rendered for the API, newest entry first.
func (s *Store) Snapshot(id string) (tokenView, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.byID[id]
	if !ok {
		return tokenView{}, false
	}
	s.loadEntries(st)
	entries := make([]Entry, 0, len(st.Entries))
	for i := len(st.Entries) - 1; i >= 0; i-- {
		e := st.Entries[i]
		e.Text = pb.StatusName(e.Status)
		entries = append(entries, e)
	}
	return tokenView{
		ID:      st.ID,
		Masked:  Masked(st.Secret),
		Status:  st.Status,
		Added:   st.Added.UnixMilli(),
		Entries: entries,
		W:       s.w,
		H:       s.h,
	}, true
}

type tokenView struct {
	ID      string  `json:"id"`
	Masked  string  `json:"masked"`
	Status  string  `json:"status"`
	Added   int64   `json:"added"`
	Entries []Entry `json:"entries"`
	W       int     `json:"w"`
	H       int     `json:"h"`
}

// Run flushes dirty token logs to disk periodically until stop is closed.
func (s *Store) Run(stop <-chan struct{}) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			s.flush()
			return
		case <-t.C:
			s.flush()
		}
	}
}

// Flush writes pending logs; call it on shutdown.
func (s *Store) Flush() { s.flush() }

func (s *Store) flush() {
	s.mu.Lock()
	todo := make(map[string][]Entry, len(s.dirty))
	for id := range s.dirty {
		todo[id] = append([]Entry(nil), s.byID[id].Entries...)
	}
	s.dirty = make(map[string]bool)
	s.mu.Unlock()

	for id, entries := range todo {
		b, err := json.Marshal(entries)
		if err != nil {
			continue
		}
		path := s.logsPath(id)
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, b, 0o600); err != nil {
			s.log.Printf("webui: save log %s: %v", id, err)
			continue
		}
		if err := os.Rename(tmp, path); err != nil {
			s.log.Printf("webui: rename log %s: %v", id, err)
		}
	}
}

func (s *Store) pushLocked(st *TokenState, e Entry) {
	// Appending to a not-yet-loaded log must preserve its persisted part,
	// otherwise the next flush would overwrite the file with only the new entry.
	s.loadEntries(st)
	st.Entries = append(st.Entries, e)
	if len(st.Entries) > entryCap {
		st.Entries = append(st.Entries[:0], st.Entries[len(st.Entries)-entryCap:]...)
	}
	s.dirty[st.ID] = true
}

func (s *Store) loadEntries(st *TokenState) {
	if st.loaded {
		return
	}
	st.loaded = true
	data, err := os.ReadFile(s.logsPath(st.ID))
	if err != nil {
		return
	}
	var list []Entry
	if err := json.Unmarshal(data, &list); err != nil {
		return
	}
	if len(list) > entryCap {
		list = list[len(list)-entryCap:]
	}
	st.Entries = list
}

func (s *Store) persistRegistryLocked() {
	list := make([]tokenFile, 0, len(s.order))
	for _, id := range s.order {
		st := s.byID[id]
		list = append(list, tokenFile{Token: hex.EncodeToString(st.Secret[:]), Added: st.Added.UnixMilli(), FromKey: st.FromKey})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Added < list[j].Added })
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	path := s.tokensPath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		s.log.Printf("webui: save tokens: %v", err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		s.log.Printf("webui: rename tokens: %v", err)
	}
}

func (s *Store) persistKeysLocked() {
	b, err := json.MarshalIndent(s.keys, "", "  ")
	if err != nil {
		return
	}
	path := s.keysPath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		s.log.Printf("webui: save access keys: %v", err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		s.log.Printf("webui: rename access keys: %v", err)
	}
}

func (s *Store) tokensPath() string { return filepath.Join(s.dir, "tokens.json") }
func (s *Store) keysPath() string   { return filepath.Join(s.dir, "access_keys.json") }
func (s *Store) logsPath(id string) string {
	return filepath.Join(s.dir, "logs", id+".json")
}

func tokenID(secret [16]byte) string {
	sum := sha256.Sum256(secret[:])
	return hex.EncodeToString(sum[:8])
}

func parseToken(s string) ([16]byte, error) {
	var out [16]byte
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 16 {
		return out, errInvalidToken
	}
	copy(out[:], b)
	return out, nil
}

var errInvalidToken = os.ErrInvalid
