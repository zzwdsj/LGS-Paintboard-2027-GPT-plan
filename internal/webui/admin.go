package webui

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// adminActionBody is implemented by admin request bodies that must re-check the
// administrator password before the action runs.
type adminActionBody interface {
	adminPassword() string
}

type actionPasswordRequest struct {
	Password string `json:"password"`
}

func (a *actionPasswordRequest) adminPassword() string { return a.Password }

type adminKeyRequest struct {
	Password string `json:"password"`
	Key      string `json:"key"`
	Invalid  bool   `json:"invalid"`
}

func (a *adminKeyRequest) adminPassword() string { return a.Password }

type adminPolicyRequest struct {
	pb.Policy
	Password string `json:"password"`
}

func (a *adminPolicyRequest) adminPassword() string { return a.Password }

type adminTokensRequest struct {
	Tokens   []string `json:"tokens"`
	Token    string   `json:"token"`
	Password string   `json:"password"`
}

func (a *adminTokensRequest) adminPassword() string { return a.Password }

type testClaimRequest struct {
	Count    int    `json:"count"`
	UID      uint32 `json:"uid"`
	Password string `json:"password"`
}

func (a *testClaimRequest) adminPassword() string { return a.Password }

// decodeAction decodes a high-impact admin request and verifies the password
// the user re-entered. It writes the error response and reports false when the
// action must not run.
func (s *Server) decodeAction(w http.ResponseWriter, r *http.Request, dst adminActionBody, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
		return false
	}
	pass := dst.adminPassword()
	if pass == "" {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "请输入管理员密码"})
		return false
	}
	if !s.admin.check(pass) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "密码错误"})
		return false
	}
	return true
}

// handleAdminRelocate forces an immediate relocation after re-checking the
// admin password.
func (s *Server) handleAdminRelocate(w http.ResponseWriter, r *http.Request) {
	var req actionPasswordRequest
	if !s.decodeAction(w, r, &req, 4<<10) {
		return
	}
	moved := s.bot.ForceRelocate()
	msg := "已按当前地形重新选择位置"
	if !moved {
		msg = "当前位置已是最优，未移动"
	}
	s.log.Printf("admin: force relocate moved=%v", moved)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "moved": moved, "message": msg})
}

// handleAdminResize forces an immediate resize after re-checking the admin
// password.
func (s *Server) handleAdminResize(w http.ResponseWriter, r *http.Request) {
	var req actionPasswordRequest
	if !s.decodeAction(w, r, &req, 4<<10) {
		return
	}
	resized := s.bot.ForceResize()
	msg := "已按当前 token 数量重新调整大小"
	switch {
	case resized:
	case s.bot.Policy().PxPerToken <= 0:
		msg = "未启用按 token 数量自动调整大小"
	default:
		msg = "当前大小已与 token 数量匹配，未调整"
	}
	s.log.Printf("admin: force resize resized=%v", resized)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "resized": resized, "message": msg})
}

// handleAdminOverview aggregates the numbers shown at the top of the admin page.
func (s *Server) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	st, _ := s.store.Stats()
	bound, total := s.bot.Bound()
	poolAll, _ := s.bot.PoolSize()
	writeJSON(w, http.StatusOK, map[string]any{
		"tokens":        total,
		"all_tokens":    poolAll,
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
		var req adminTokensRequest
		if !s.decodeAction(w, r, &req, 1<<20) {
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
			results = append(results, s.addToken(secret, false))
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": results})
	}
}

// handleAdminTokenItem deletes one token by id.
func (s *Server) handleAdminTokenItem(w http.ResponseWriter, r *http.Request) {
	var req actionPasswordRequest
	if !s.decodeAction(w, r, &req, 4<<10) {
		return
	}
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

// handleAdminPurgeInvalid deletes access-key tokens that the server rejected as
// invalid, removing them from the registry and the live drawing pool.
func (s *Server) handleAdminPurgeInvalid(w http.ResponseWriter, r *http.Request) {
	var req actionPasswordRequest
	if !s.decodeAction(w, r, &req, 4<<10) {
		return
	}
	secrets := s.store.DeleteInvalidKeyTokens()
	for _, secret := range secrets {
		s.bot.RemoveToken(secret)
	}
	s.log.Printf("admin: purge invalid key tokens removed=%d", len(secrets))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": len(secrets)})
}

// handleAdminKeys lists or deletes access keys.
func (s *Server) handleAdminKeys(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"keys": s.store.KeyDetails(), "count": s.store.KeyCount()})
	case http.MethodDelete:
		var req actionPasswordRequest
		if !s.decodeAction(w, r, &req, 4<<10) {
			return
		}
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

// handleAdminKeyVerify exchanges one stored access key with the official server
// right now. The official server only checks keys in luogu mode, so this is
// refused while the event is still in its test phase.
func (s *Server) handleAdminKeyVerify(w http.ResponseWriter, r *http.Request) {
	var req adminKeyRequest
	if !s.decodeAction(w, r, &req, 4<<10) {
		return
	}
	if req.Key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少 key"})
		return
	}
	if mode := s.accessMode(); mode != "luogu" {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "测试阶段官方服务器不校验 Access Key，请在正式阶段再校验"})
		return
	}
	k, ok := s.store.FindKey(req.Key)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "Access Key 不存在"})
		return
	}
	res := s.verifyKey(k)
	s.log.Printf("admin: verify key %s ok=%v", maskKey(req.Key), res.OK)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

// handleAdminKeyInvalid marks or unmarks a stored access key by hand.
func (s *Server) handleAdminKeyInvalid(w http.ResponseWriter, r *http.Request) {
	var req adminKeyRequest
	if !s.decodeAction(w, r, &req, 4<<10) {
		return
	}
	if req.Key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少 key"})
		return
	}
	if !s.store.SetKeyInvalid(req.Key, req.Invalid) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "Access Key 不存在"})
		return
	}
	s.log.Printf("admin: key %s marked invalid=%v", maskKey(req.Key), req.Invalid)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleAdminPurgeInvalidKeys deletes every access key marked invalid.
func (s *Server) handleAdminPurgeInvalidKeys(w http.ResponseWriter, r *http.Request) {
	var req actionPasswordRequest
	if !s.decodeAction(w, r, &req, 4<<10) {
		return
	}
	removed := s.store.DeleteInvalidKeys()
	s.log.Printf("admin: purge invalid keys removed=%d", removed)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed, "keys": s.store.KeyCount()})
}

// handleAdminPolicy reads or updates the runtime policy.
func (s *Server) handleAdminPolicy(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.bot.Policy())
	case http.MethodPost:
		var req adminPolicyRequest
		if !s.decodeAction(w, r, &req, 8<<10) {
			return
		}
		s.bot.SetPolicy(req.Policy)
		cur := s.bot.Policy()
		if err := s.store.SavePolicy(cur); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "策略已应用但保存失败：" + err.Error()})
			return
		}
		if req.CaptionScale > 0 {
			s.applyCaptionScale(cur.CaptionScale)
		}
		s.log.Printf("admin: policy updated %+v", cur)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "policy": cur})
	}
}

// handleAdminReclaim re-claims tokens for every stored access key.
func (s *Server) handleAdminReclaim(w http.ResponseWriter, r *http.Request) {
	var req actionPasswordRequest
	if !s.decodeAction(w, r, &req, 4<<10) {
		return
	}
	results, err := s.reclaimKeys()
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results, "keys": s.store.KeyCount()})
}

const (
	// maxTestClaim bounds one batch so a typo cannot run for days.
	maxTestClaim = 2000
	// testClaimInterval keeps us under the server's 120 requests/minute per IP
	// limit while leaving headroom for normal traffic.
	testClaimInterval = 600 * time.Millisecond
	// testClaimFailStreak aborts a batch when the server keeps rejecting us.
	testClaimFailStreak = 10
)

type testClaimStatus struct {
	Running  bool   `json:"running"`
	UID      uint32 `json:"uid"`
	Count    int    `json:"count"`
	Done     int    `json:"done"`
	OK       int    `json:"ok"`
	Failed   int    `json:"failed"`
	Message  string `json:"message"`
	Started  int64  `json:"started"`
	Finished int64  `json:"finished"`
}

// testClaimJob tracks one background bulk-claim run.
type testClaimJob struct {
	mu       sync.Mutex
	running  bool
	uid      uint32
	count    int
	done     int
	ok       int
	failed   int
	message  string
	started  int64
	finished int64
}

func (j *testClaimJob) begin(uid uint32, count int) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.running {
		return false
	}
	j.running = true
	j.uid, j.count = uid, count
	j.done, j.ok, j.failed = 0, 0, 0
	j.message = "申请中"
	j.started = time.Now().UnixMilli()
	j.finished = 0
	return true
}

func (j *testClaimJob) step(ok bool, msg string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.done++
	if ok {
		j.ok++
	} else {
		j.failed++
	}
	j.message = msg
}

func (j *testClaimJob) finish(msg string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.running = false
	j.message = msg
	j.finished = time.Now().UnixMilli()
}

func (j *testClaimJob) snapshot() testClaimStatus {
	j.mu.Lock()
	defer j.mu.Unlock()
	return testClaimStatus{
		Running: j.running, UID: j.uid, Count: j.count, Done: j.done,
		OK: j.ok, Failed: j.failed, Message: j.message,
		Started: j.started, Finished: j.finished,
	}
}

// handleAdminTestClaim starts or reports a bulk anonymous token claim. It only
// works while the server is in the test phase (access_mode=none); each request
// uses its own uid because a repeated claim for the same uid invalidates the
// previous paint token.
func (s *Server) handleAdminTestClaim(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.testJob.snapshot())
	case http.MethodPost:
		if !s.lim.allow("test-claim:"+clientIP(r), 3) {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "操作过于频繁，请稍后再试"})
			return
		}
		var req testClaimRequest
		if !s.decodeAction(w, r, &req, 4<<10) {
			return
		}
		if req.Count < 1 || req.Count > maxTestClaim {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("数量需在 1..%d 之间", maxTestClaim)})
			return
		}
		if req.UID == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "起始 UID 必须大于 0"})
			return
		}
		if uint64(req.UID)+uint64(req.Count)-1 > uint64(^uint32(0)) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "UID 范围溢出"})
			return
		}
		meta, err := setup.FetchMeta(s.server)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "读取服务器信息失败：" + err.Error()})
			return
		}
		if meta.Issuance.AccessMode != "none" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "当前服务器不是测试阶段（access_mode=none），请使用 Access Key 申请"})
			return
		}
		if !s.testJob.begin(req.UID, req.Count) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "批量申请任务仍在进行中"})
			return
		}
		s.log.Printf("admin: test-claim started uid=%d count=%d", req.UID, req.Count)
		go s.runTestClaim(req.UID, req.Count)
		writeJSON(w, http.StatusAccepted, s.testJob.snapshot())
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}

// runTestClaim claims tokens sequentially, one uid per token, and adds each to
// the drawing pool.
func (s *Server) runTestClaim(uid uint32, count int) {
	streak := 0
	for i := 0; i < count; i++ {
		if i > 0 {
			time.Sleep(testClaimInterval)
		}
		u := uid + uint32(i)
		secret, err := setup.ClaimToken(s.server, u)
		if err != nil {
			streak++
			s.testJob.step(false, fmt.Sprintf("UID %d 申请失败：%v", u, err))
			if streak >= testClaimFailStreak {
				s.testJob.finish(fmt.Sprintf("连续失败 %d 次，已停止", streak))
				s.log.Printf("admin: test-claim aborted after %d failures", streak)
				return
			}
			continue
		}
		sub := s.addToken(secret, false)
		if sub.OK && sub.Status != "duplicate" {
			streak = 0
			s.testJob.step(true, fmt.Sprintf("UID %d 申请成功", u))
			continue
		}
		streak++
		s.testJob.step(false, fmt.Sprintf("UID %d：%s", u, sub.Message))
		if streak >= testClaimFailStreak {
			s.testJob.finish(fmt.Sprintf("连续失败 %d 次，已停止", streak))
			s.log.Printf("admin: test-claim aborted after %d failures", streak)
			return
		}
	}
	s.testJob.finish("批量申请完成")
	s.log.Printf("admin: test-claim finished uid=%d count=%d", uid, count)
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
