package webui

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"paintboard/internal/pb"
	"paintboard/internal/setup"
)

const (
	adminCookie   = "pb_admin"
	adminSessions = 8 * time.Hour
)

// adminAuth keeps the admin password (hashed) and the active sessions. The
// password can come from PB_ADMIN_PASSWORD or from data/admin.json, which the
// admin UI writes when the password is changed at runtime.
type adminAuth struct {
	mu       sync.Mutex
	salt     []byte
	passHash [32]byte
	hasPass  bool
	sessions map[string]time.Time
	path     string
}

type adminFile struct {
	Salt string `json:"salt"`
	Hash string `json:"hash"`
}

func newAdminAuth(dir string) *adminAuth {
	return &adminAuth{
		sessions: make(map[string]time.Time),
		path:     filepath.Join(dir, "admin.json"),
	}
}

func dataFilePath(dir, name string) string { return filepath.Join(dir, name) }

// SetPassword stores a new password, persisting a salted hash when dir is set.
// When persist is false the password is only used in memory.
func (a *adminAuth) SetPassword(pass string, persist bool) error {
	if len(pass) < 6 {
		return errShortPassword
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	sum := hashPass(salt, pass)
	a.mu.Lock()
	a.salt = salt
	a.passHash = sum
	a.hasPass = true
	a.sessions = make(map[string]time.Time)
	a.mu.Unlock()
	if !persist {
		return nil
	}
	b, err := json.MarshalIndent(adminFile{Salt: hex.EncodeToString(salt), Hash: hex.EncodeToString(sum[:])}, "", "  ")
	if err != nil {
		return err
	}
	tmp := a.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, a.path)
}

// Load restores a previously persisted password.
func (a *adminAuth) Load() bool {
	data, err := os.ReadFile(a.path)
	if err != nil {
		return false
	}
	var f adminFile
	if err := json.Unmarshal(data, &f); err != nil {
		return false
	}
	salt, err1 := hex.DecodeString(f.Salt)
	sum, err2 := hex.DecodeString(f.Hash)
	if err1 != nil || err2 != nil || len(sum) != 32 {
		return false
	}
	a.mu.Lock()
	copy(a.passHash[:], sum)
	a.salt = salt
	a.hasPass = true
	a.mu.Unlock()
	return true
}

func hashPass(salt []byte, pass string) [32]byte {
	h := sha256.New()
	h.Write(salt)
	h.Write([]byte(pass))
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// check verifies a password in constant time.
func (a *adminAuth) check(pass string) bool {
	a.mu.Lock()
	has, want, salt := a.hasPass, a.passHash, append([]byte(nil), a.salt...)
	a.mu.Unlock()
	if !has || len(salt) == 0 {
		return false
	}
	got := hashPass(salt, pass)
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

// newSession mints a session token.
func (a *adminAuth) newSession() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(buf)
	a.mu.Lock()
	// Drop expired sessions while we are here.
	now := time.Now()
	for k, exp := range a.sessions {
		if now.After(exp) {
			delete(a.sessions, k)
		}
	}
	a.sessions[tok] = now.Add(adminSessions)
	a.mu.Unlock()
	return tok, nil
}

func (a *adminAuth) valid(tok string) bool {
	if tok == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	exp, ok := a.sessions[tok]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(a.sessions, tok)
		return false
	}
	return true
}

func (a *adminAuth) drop(tok string) {
	a.mu.Lock()
	delete(a.sessions, tok)
	a.mu.Unlock()
}

var errShortPassword = &adminError{"密码至少需要 6 位"}

type adminError struct{ msg string }

func (e *adminError) Error() string { return e.msg }

// GeneratePassword returns a random 24 character alphanumeric password.
func GeneratePassword() string {
	const alphabet = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "paintboard-admin"
	}
	for i := range buf {
		buf[i] = alphabet[int(buf[i])%len(alphabet)]
	}
	return string(buf)
}

// adminGuard wraps a handler so it only runs for an authenticated admin.
func (s *Server) adminGuard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.admin.valid(s.sessionToken(r)) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "未登录或登录已过期"})
			return
		}
		h(w, r)
	}
}

func (s *Server) sessionToken(r *http.Request) string {
	c, err := r.Cookie(adminCookie)
	if err != nil {
		return ""
	}
	return c.Value
}

// handleAdminPage serves the admin single-page UI.
func (s *Server) handleAdminPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-cache, must-revalidate")
	data, err := staticFS.ReadFile("static/admin.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(data)
}

type loginRequest struct {
	Password string `json:"password"`
}

func (s *Server) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	if !s.lim.allow("admin:"+clientIP(r), 10) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "尝试过于频繁，请稍后再试"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var req loginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
		return
	}
	if !s.admin.check(req.Password) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "密码错误"})
		return
	}
	tok, err := s.admin.newSession()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "无法创建会话"})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     adminCookie,
		Value:    tok,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(adminSessions.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	if tok := s.sessionToken(r); tok != "" {
		s.admin.drop(tok)
	}
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAdminSession(w http.ResponseWriter, r *http.Request) {
	ok := s.admin.valid(s.sessionToken(r))
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": ok})
}

type passwordRequest struct {
	Old string `json:"old"`
	New string `json:"new"`
}

func (s *Server) handleAdminPassword(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var req passwordRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
		return
	}
	if !s.admin.check(req.Old) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "原密码不正确"})
		return
	}
	if err := s.admin.SetPassword(req.New, true); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleAdminOverview aggregates the numbers shown at the top of the admin page.
func (s *Server) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	st, _ := s.store.Stats()
	bound, total := s.bot.Bound()
	writeJSON(w, http.StatusOK, map[string]any{
		"tokens":        total,
		"bound":         bound,
		"access_keys":   s.store.KeyCount(),
		"paints_ok":     st.PaintsOK,
		"paints_reject": st.PaintsReject,
		"version":       st.Version,
		"target_px":     st.TargetPx,
		"pos_x":         st.PosX,
		"pos_y":         st.PosY,
		"img_w":         st.ImgW,
		"img_h":         st.ImgH,
		"board_w":       st.BoardW,
		"board_h":       st.BoardH,
		"fg_done":       st.FgDone,
		"fg_total":      st.FgTotal,
		"layer":         st.Layer,
		"scale":         st.Scale,
		"server":        s.server,
		"policy":        s.bot.Policy(),
	})
}

// handleAdminTokens lists or adds tokens.
func (s *Server) handleAdminTokens(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"tokens": s.store.Tokens(), "count": s.store.TokenCount()})
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var req submitRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		raw := req.Tokens
		if len(raw) == 0 && req.Token != "" {
			raw = []string{req.Token}
		}
		results := make([]submitResult, 0, len(raw))
		for _, item := range raw {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			secret, err := setup.ParseUUID(item)
			if err != nil {
				results = append(results, submitResult{
					Masked:  setup.MaskToken(item),
					Status:  "invalid",
					Message: "格式不正确",
				})
				continue
			}
			results = append(results, s.addToken(secret))
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": results})
	}
}

// handleAdminTokenItem deletes one token by id.
func (s *Server) handleAdminTokenItem(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少 id"})
		return
	}
	secret, ok := s.store.DeleteToken(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "token 不存在"})
		return
	}
	s.bot.RemoveToken(secret)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleAdminKeys lists or deletes access keys.
func (s *Server) handleAdminKeys(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"keys": s.store.KeyDetails(), "count": s.store.KeyCount()})
	case http.MethodDelete:
		key := r.URL.Query().Get("key")
		if key == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少 key"})
			return
		}
		if !s.store.DeleteKey(key) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "Access Key 不存在"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// handleAdminPolicy reads or updates the runtime policy.
func (s *Server) handleAdminPolicy(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.bot.Policy())
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		var p pb.Policy
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		s.bot.SetPolicy(p)
		cur := s.bot.Policy()
		if err := s.store.SavePolicy(cur); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "策略已应用但保存失败：" + err.Error()})
			return
		}
		s.log.Printf("admin: policy updated %+v", cur)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "policy": cur})
	}
}

// handleAdminReclaim re-claims tokens for every stored access key.
func (s *Server) handleAdminReclaim(w http.ResponseWriter, r *http.Request) {
	results, err := s.reclaimKeys()
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results, "keys": s.store.KeyCount()})
}

// handleAdminLogs returns the paint log for one token.
func (s *Server) handleAdminLogs(w http.ResponseWriter, r *http.Request) {
	s.handleLog(w, r)
}

// credentialLookup is the admin view of one token or Access Key together with
// the stored key -> token mapping.
type credentialLookup struct {
	Found bool         `json:"found"`
	Kind  string       `json:"kind"` // token, key, unknown
	Token *lookupToken `json:"token,omitempty"`
	Key   *lookupKey   `json:"key,omitempty"`
}

type lookupToken struct {
	ID      string `json:"id"`
	Masked  string `json:"masked"`
	Token   string `json:"token"`
	Status  string `json:"status"`
	Added   int64  `json:"added"`
	Entries int    `json:"entries"`
}

type lookupKey struct {
	Key     string `json:"key"`
	UID     uint32 `json:"uid"`
	Added   int64  `json:"added"`
	Claimed int64  `json:"claimed,omitempty"`
	Token   string `json:"token,omitempty"`
}

// handleAdminLookup resolves a token or an Access Key. The input is classified
// the same way as the public submit box: 32 hex digits are a token, anything
// else is treated as an Access Key. The response carries both sides of the
// mapping when they exist.
func (s *Server) handleAdminLookup(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请输入 token 或 Access Key"})
		return
	}
	if secret, err := setup.ParseUUID(q); err == nil {
		token := hex.EncodeToString(secret[:])
		resp := credentialLookup{Kind: "token", Token: s.lookupToken(token)}
		if resp.Token != nil {
			resp.Found = true
		}
		if k, ok := s.store.KeyForToken(token); ok {
			resp.Found = true
			resp.Key = keyLookup(k)
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if k, ok := s.store.FindKey(q); ok {
		resp := credentialLookup{Found: true, Kind: "key", Key: keyLookup(k)}
		if k.Token != "" {
			resp.Token = s.lookupToken(k.Token)
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	writeJSON(w, http.StatusOK, credentialLookup{Found: false, Kind: "unknown"})
}

func keyLookup(k AccessKey) *lookupKey {
	return &lookupKey{Key: k.Key, UID: k.UID, Added: k.Added, Claimed: k.Claimed, Token: k.Token}
}

// lookupToken describes a submitted token, or nil when the token was never
// stored. The full hexadecimal token is included for the admin view.
func (s *Server) lookupToken(token string) *lookupToken {
	secret, err := setup.ParseUUID(token)
	if err != nil {
		return nil
	}
	view, ok := s.store.Snapshot(tokenID(secret))
	if !ok {
		return nil
	}
	return &lookupToken{
		ID:      view.ID,
		Masked:  view.Masked,
		Token:   hex.EncodeToString(secret[:]),
		Status:  view.Status,
		Added:   view.Added,
		Entries: len(view.Entries),
	}
}
