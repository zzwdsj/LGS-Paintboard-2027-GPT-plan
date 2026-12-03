package webui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"paintboard/internal/pb"
)

const (
	// entryCap bounds how many records are kept per token (and on disk).
	entryCap = 400
	// tokenCap bounds how many submitted tokens are tracked.
	tokenCap = 256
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
	ID     string
	Secret [16]byte
	Added  time.Time
	Status string // queued, bound, invalid
	ring   entryRing
}

// entryRing keeps the most recent entryCap entries without shifting the slice
// on every paint. A plain append-then-reslice would copy 400 structs per record,
// which is thousands of copies a second across all tokens.
type entryRing struct {
	buf  []Entry
	head int // index of the oldest entry; only non-zero once the ring is full
}

func (r *entryRing) push(e Entry) {
	if len(r.buf) < entryCap {
		r.buf = append(r.buf, e)
		return
	}
	r.buf[r.head] = e
	r.head++
	if r.head == entryCap {
		r.head = 0
	}
}

// empty reports whether the ring has no entries.
func (r *entryRing) empty() bool { return len(r.buf) == 0 }

// list returns the entries oldest first.
func (r *entryRing) list() []Entry {
	if r.head == 0 {
		return r.buf
	}
	out := make([]Entry, 0, len(r.buf))
	out = append(out, r.buf[r.head:]...)
	out = append(out, r.buf[:r.head]...)
	return out
}

// set replaces the ring contents with entries (oldest first).
func (r *entryRing) set(entries []Entry) {
	r.buf = append(r.buf[:0], entries...)
	r.head = 0
}

type tokenFile struct {
	Token string `json:"token"`
	Added int64  `json:"added"`
}

// Store keeps submitted tokens and their recent paint logs, persisting both to
// a data directory. It is safe for concurrent use.
type Store struct {
	mu       sync.Mutex
	dir      string
	log      *log.Logger
	byID     map[string]*TokenState
	byKey    map[[16]byte]string
	order    []string
	dirty    map[string]bool
	w, h     int
	stats    pb.Stats
	hasStats bool
}

// NewStore loads previously submitted tokens and their logs from dir.
func NewStore(dir string, w, h int, logger *log.Logger) (*Store, error) {
	s := &Store{
		dir:   dir,
		log:   logger,
		byID:  make(map[string]*TokenState),
		byKey: make(map[[16]byte]string),
		dirty: make(map[string]bool),
		w:     w,
		h:     h,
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
			st := &TokenState{ID: tokenID(secret), Secret: secret, Added: time.UnixMilli(item.Added), Status: "queued"}
			s.loadEntries(st)
			s.byID[st.ID] = st
			s.byKey[secret] = st.ID
			s.order = append(s.order, st.ID)
		}
	}
	return s, nil
}

// Persisted returns the tokens that should be re-registered with the bot.
func (s *Store) Persisted() [][16]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][16]byte, 0, len(s.order))
	for _, id := range s.order {
		out = append(out, s.byID[id].Secret)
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

// Full reports whether the store reached its token cap.
func (s *Store) Full() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.order) >= tokenCap
}

// Add records a submitted token and persists the registry.
func (s *Store) Add(secret [16]byte) *TokenState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.byKey[secret]; ok {
		return s.byID[id]
	}
	st := &TokenState{ID: tokenID(secret), Secret: secret, Added: time.Now(), Status: "queued"}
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
	entries := make([]Entry, 0, len(st.ring.buf))
	// Walk the ring backwards so the newest entry comes first.
	for i := len(st.ring.buf) - 1; i >= 0; i-- {
		e := st.ring.buf[(st.ring.head+i)%len(st.ring.buf)]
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
		todo[id] = s.byID[id].ring.list()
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
	st.ring.push(e)
	s.dirty[st.ID] = true
}

func (s *Store) loadEntries(st *TokenState) {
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
	st.ring.set(list)
}

func (s *Store) persistRegistryLocked() {
	list := make([]tokenFile, 0, len(s.order))
	for _, id := range s.order {
		st := s.byID[id]
		list = append(list, tokenFile{Token: hex.EncodeToString(st.Secret[:]), Added: st.Added.UnixMilli()})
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

func (s *Store) tokensPath() string { return filepath.Join(s.dir, "tokens.json") }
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
