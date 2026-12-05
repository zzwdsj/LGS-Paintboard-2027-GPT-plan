package webui

import (
	"context"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"paintboard/internal/pb"
	"paintboard/internal/setup"
)

//go:embed static
var staticFS embed.FS

// accessModeTTL bounds how often the upstream issuance mode is re-read.
const accessModeTTL = time.Minute

// Server exposes the web UI and its JSON API.
type Server struct {
	store   *Store
	bot     *pb.Bot
	log     *log.Logger
	lim     *limiter
	fs      http.Handler
	server  string
	admin   *adminAuth
	testJob *testClaimJob

	modeMu   sync.Mutex
	mode     string // upstream issuance.access_mode, cached for accessModeTTL
	modeTime time.Time
	modeHook func(string) // called when the cached mode changes

	captionScaleMu   sync.Mutex
	captionScaleHook func(float64) // called when the admin saves a caption font scale
}

// NewServer wires the UI to a running bot. server is the paintboard base URL
// used to claim paint tokens from submitted access keys. adminPassword is the
// initial admin password; an empty value leaves the admin API disabled until a
// password is configured.
func NewServer(store *Store, bot *pb.Bot, logger *log.Logger, server, adminPassword string) (*Server, error) {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}
	s := &Server{
		store:   store,
		bot:     bot,
		log:     logger,
		lim:     newLimiter(),
		fs:      http.FileServer(http.FS(sub)),
		server:  strings.TrimRight(server, "/"),
		admin:   newAdminAuth(store.DataDir()),
		testJob: &testClaimJob{},
	}
	if !s.admin.Load() {
		if adminPassword == "" {
			adminPassword = GeneratePassword()
			logger.Printf("admin: generated password %s (saved to %s)", adminPassword, dataFilePath(store.DataDir(), "admin.json"))
		}
		if err := s.admin.SetPassword(adminPassword, true); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/tokens", s.handleSubmit)
	mux.HandleFunc("POST /api/claim", s.handleClaim)
	mux.HandleFunc("POST /api/reclaim", s.handleReclaim)
	mux.HandleFunc("GET /api/keys", s.handleKeys)
	mux.HandleFunc("GET /api/log", s.handleLog)
	mux.HandleFunc("GET /api/stats", s.handleStats)

	// Admin page and API.
	mux.HandleFunc("GET /admin", s.handleAdminPage)
	mux.HandleFunc("GET /admin/{$}", s.handleAdminPage)
	mux.HandleFunc("POST /admin/api/login", s.handleAdminLogin)
	mux.HandleFunc("POST /admin/api/logout", s.handleAdminLogout)
	mux.HandleFunc("GET /admin/api/session", s.handleAdminSession)
	mux.HandleFunc("POST /admin/api/password", s.adminGuard(s.handleAdminPassword))
	mux.HandleFunc("GET /admin/api/overview", s.adminGuard(s.handleAdminOverview))
	mux.HandleFunc("GET /admin/api/tokens", s.adminGuard(s.handleAdminTokens))
	mux.HandleFunc("POST /admin/api/tokens", s.adminGuard(s.handleAdminTokens))
	mux.HandleFunc("DELETE /admin/api/tokens/item", s.adminGuard(s.handleAdminTokenItem))
	mux.HandleFunc("POST /admin/api/tokens/purge-invalid", s.adminGuard(s.handleAdminPurgeInvalid))
	mux.HandleFunc("GET /admin/api/keys", s.adminGuard(s.handleAdminKeys))
	mux.HandleFunc("DELETE /admin/api/keys", s.adminGuard(s.handleAdminKeys))
	mux.HandleFunc("POST /admin/api/keys/verify", s.adminGuard(s.handleAdminKeyVerify))
	mux.HandleFunc("POST /admin/api/keys/invalid", s.adminGuard(s.handleAdminKeyInvalid))
	mux.HandleFunc("POST /admin/api/keys/purge-invalid", s.adminGuard(s.handleAdminPurgeInvalidKeys))
	mux.HandleFunc("GET /admin/api/policy", s.adminGuard(s.handleAdminPolicy))
	mux.HandleFunc("POST /admin/api/policy", s.adminGuard(s.handleAdminPolicy))
	mux.HandleFunc("POST /admin/api/relocate", s.adminGuard(s.handleAdminRelocate))
	mux.HandleFunc("POST /admin/api/resize", s.adminGuard(s.handleAdminResize))
	mux.HandleFunc("POST /admin/api/reclaim", s.adminGuard(s.handleAdminReclaim))
	mux.HandleFunc("GET /admin/api/test-claim", s.adminGuard(s.handleAdminTestClaim))
	mux.HandleFunc("POST /admin/api/test-claim", s.adminGuard(s.handleAdminTestClaim))
	mux.HandleFunc("GET /admin/api/logs", s.adminGuard(s.handleAdminLogs))
	mux.HandleFunc("GET /admin/api/lookup", s.adminGuard(s.handleAdminLookup))

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	})
	mux.Handle("/", noCache(s.fs))
	return mux
}

// noCache keeps the single-page UI from sticking in a stale browser cache
// after redeploys.
func noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache, must-revalidate")
		h.ServeHTTP(w, r)
	})
}

type submitResult struct {
	Masked  string `json:"masked"`
	ID      string `json:"id,omitempty"`
	OK      bool   `json:"ok"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

type submitRequest struct {
	Tokens []string `json:"tokens"`
	Token  string   `json:"token"`
}

func (s *Server) handleSubmit(w http.ResponseWriter, r *http.Request) {
	if !s.lim.allow(clientIP(r), 60) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "请求过于频繁，请稍后再试"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	var req submitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
		return
	}
	raw := req.Tokens
	if len(raw) == 0 && req.Token != "" {
		raw = []string{req.Token}
	}
	if len(raw) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请填写 token"})
		return
	}
	// While the board is in its test phase (access_mode=none) the upstream issues
	// paint tokens for a bare UID, so raw tokens are not accepted here: users must
	// submit an Access Key, which the server exchanges for a token. Once the
	// official phase starts (access_mode=luogu) pasted tokens are accepted again.
	if s.accessMode() == "none" {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前为测试阶段，只支持提交 Access Key；正式阶段开放 token 提交"})
		return
	}

	results := make([]submitResult, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		res := submitResult{Masked: setup.MaskToken(item)}
		secret, err := setup.ParseUUID(item)
		if err != nil {
			res.Status = "invalid"
			res.Message = "格式不正确，应为 32 位十六进制（UUID）"
			results = append(results, res)
			continue
		}
		res.Masked = Masked(secret)
		results = append(results, s.addToken(secret, false))
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// addToken registers a parsed paint token with the bot and the store. fromKey
// marks tokens obtained by exchanging a Luogu access key, which are preferred
// when the drawing pool is capped.
func (s *Server) addToken(secret [16]byte, fromKey bool) submitResult {
	res := submitResult{Masked: Masked(secret)}
	if s.store.Exists(secret) {
		if fromKey {
			// The same token was stored earlier without provenance; remember
			// that it now comes from an access key so it gets priority.
			s.store.AddWithSource(secret, true)
			s.bot.AddTokenFrom(secret, true)
		}
		res.OK = true
		res.Status = "duplicate"
		res.Message = "该 token 已提交过"
		return res
	}
	if _, added := s.bot.AddTokenFrom(secret, fromKey); !added {
		res.Status = "duplicate"
		res.Message = "该 token 已在绘制队列中"
		return res
	}
	st := s.store.AddWithSource(secret, fromKey)
	res.OK = true
	res.ID = st.ID
	res.Status = "queued"
	if s.bot.Active(secret) {
		res.Message = "已加入绘制队列，稍后自动绑定"
	} else {
		res.Status = "stored"
		res.Message = "已保存；当前参与绘制的 token 已达上限，名额空出后自动启用"
	}
	s.log.Printf("webui: token %s submitted (from_key=%v, active=%v)", st.ID, fromKey, s.bot.Active(secret))
	return res
}

type claimRequest struct {
	UID        uint32   `json:"uid"`
	AccessKey  string   `json:"access_key"`
	AccessKeys []string `json:"access_keys"`
}

// handleClaim exchanges Luogu uid + access keys for paint tokens and queues
// them, so official deployments never need raw tokens pasted into the page.
// Keys are stored first, so a key that the upstream rejects right now can be
// re-used once the event starts enforcing them.
func (s *Server) handleClaim(w http.ResponseWriter, r *http.Request) {
	if !s.lim.allow(clientIP(r), 20) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "请求过于频繁，请稍后再试"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	var req claimRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
		return
	}
	if req.UID == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请填写洛谷 UID"})
		return
	}
	keys := req.AccessKeys
	if strings.TrimSpace(req.AccessKey) != "" {
		keys = append(keys, req.AccessKey)
	}
	cleaned := make([]string, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		cleaned = append(cleaned, k)
	}
	if len(cleaned) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请填写 Access Key"})
		return
	}

	type claimResult struct {
		submitResult
		Stored     bool   `json:"stored"`
		PaintToken string `json:"paint_token,omitempty"`
	}
	results := make([]claimResult, 0, len(cleaned))
	for _, key := range cleaned {
		if !setup.ValidAccessKey(key) {
			results = append(results, claimResult{submitResult: submitResult{
				Masked:  setup.MaskToken(key),
				OK:      false,
				Message: fmt.Sprintf("Access Key 格式不正确：应为 %d 位字母、数字、-、_、+ 或 /", setup.AccessKeyLen),
			}})
			continue
		}
		stored := s.store.AddKey(key, req.UID)
		out := claimResult{Stored: stored}
		secret, err := setup.ClaimTokenWithKey(s.server, req.UID, key)
		if err != nil {
			s.log.Printf("webui: claim uid=%d failed: %v", req.UID, err)
			msg := "Access Key 已保存，但申请 token 失败：" + err.Error()
			if isBadAccessKey(err) {
				s.store.SetKeyInvalid(key, true)
				msg = "Access Key 无效：官方服务器拒绝（BAD_ACCESS_KEY），请重新申领"
			}
			out.submitResult = submitResult{
				Masked:  setup.MaskToken(key),
				OK:      true,
				Status:  "stored",
				Message: msg,
			}
			results = append(results, out)
			continue
		}
		raw := hex.EncodeToString(secret[:])
		out.submitResult = s.addToken(secret, true)
		out.PaintToken = raw
		s.store.MarkKeyClaimed(key, raw)
		if stored {
			out.Message += "；Access Key 已单独保存"
		}
		results = append(results, out)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// keyView is the public (masked) view of a stored access key.
type keyView struct {
	Masked   string `json:"masked"`
	UID      string `json:"uid"`
	Added    int64  `json:"added"`
	Claimed  int64  `json:"claimed,omitempty"`
	HasToken bool   `json:"has_token"`
	Invalid  bool   `json:"invalid,omitempty"`
}

func maskKey(key string) string {
	if len(key) <= 8 {
		return "****"
	}
	return key[:4] + "…" + key[len(key)-4:]
}

// handleKeys lists the stored access keys, masked, so the page can show what
// has been collected without exposing the credentials themselves.
func (s *Server) handleKeys(w http.ResponseWriter, r *http.Request) {
	keys := s.store.Keys()
	out := make([]keyView, 0, len(keys))
	for _, k := range keys {
		out = append(out, keyView{
			Masked:   maskKey(k.Key),
			UID:      MaskUID(k.UID),
			Added:    k.Added,
			Claimed:  k.Claimed,
			HasToken: k.Token != "",
			Invalid:  k.Invalid,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": out, "count": len(out)})
}

// handleReclaim re-claims paint tokens for every stored access key that does
// not have one yet. It is meant for the moment the official event starts
// enforcing access keys, and is safe to call repeatedly.
func (s *Server) handleReclaim(w http.ResponseWriter, r *http.Request) {
	if !s.lim.allow(clientIP(r), 6) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "请求过于频繁，请稍后再试"})
		return
	}
	results, err := s.reclaimKeys()
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results, "keys": s.store.KeyCount()})
}

// reclaimResult reports one access key's re-claim attempt.
type reclaimResult struct {
	Masked  string `json:"masked"`
	UID     string `json:"uid"`
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// isBadAccessKey reports whether the upstream rejected the access key itself
// rather than failing for a network or server reason. Only the official
// (luogu) mode checks keys, so this never fires during the test phase.
func isBadAccessKey(err error) bool {
	return err != nil && strings.Contains(err.Error(), "BAD_ACCESS_KEY")
}

// verifyKey exchanges one stored access key and records the outcome. It serves
// both the automatic re-claim and the admin's manual verification.
func (s *Server) verifyKey(k AccessKey) reclaimResult {
	res := reclaimResult{Masked: maskKey(k.Key), UID: MaskUID(k.UID)}
	secret, err := setup.ClaimTokenWithKey(s.server, k.UID, k.Key)
	if err != nil {
		if isBadAccessKey(err) {
			s.store.SetKeyInvalid(k.Key, true)
			res.Message = "Access Key 无效：官方服务器拒绝（BAD_ACCESS_KEY），请重新申领"
		} else {
			res.Message = "申请失败：" + err.Error()
		}
		return res
	}
	rawTok := hex.EncodeToString(secret[:])
	sub := s.addToken(secret, true)
	s.store.MarkKeyClaimed(k.Key, rawTok)
	res.OK = sub.OK
	res.Message = sub.Message
	return res
}

// reclaimKeys walks the stored access keys and exchanges the ones without a
// paint token, adding every issued token to the drawing queue. Keys already
// marked invalid are skipped until the user submits a replacement.
func (s *Server) reclaimKeys() ([]reclaimResult, error) {
	if _, err := setup.FetchMeta(s.server); err != nil {
		return nil, err
	}
	keys := s.store.Keys()
	out := make([]reclaimResult, 0, len(keys))
	for _, k := range keys {
		if k.Token != "" || k.Invalid {
			continue
		}
		out = append(out, s.verifyKey(k))
	}
	return out, nil
}

// accessMode reports the upstream issuance mode, caching it for a minute. An
// empty string means the metadata could not be read; submissions then stay open
// so a transient upstream failure does not lock users out completely.
func (s *Server) accessMode() string {
	s.modeMu.Lock()
	mode, at := s.mode, s.modeTime
	s.modeMu.Unlock()
	if mode != "" && time.Since(at) < accessModeTTL {
		return mode
	}
	meta, err := setup.FetchMeta(s.server)
	if err != nil {
		return mode
	}
	s.cacheAccessMode(meta.Issuance.AccessMode)
	return meta.Issuance.AccessMode
}

// SetAccessModeHook installs a callback that runs whenever the upstream
// issuance mode changes. The bot uses it to drop the test-phase caption from
// the target the moment the official event starts.
func (s *Server) SetAccessModeHook(fn func(string)) {
	s.modeMu.Lock()
	s.modeHook = fn
	s.modeMu.Unlock()
}

// SetCaptionScaleHook installs a callback that runs whenever the admin saves a
// new on-canvas caption font multiplier. The host applies it and rebuilds the
// target so the change is visible immediately.
func (s *Server) SetCaptionScaleHook(fn func(float64)) {
	s.captionScaleMu.Lock()
	s.captionScaleHook = fn
	s.captionScaleMu.Unlock()
}

func (s *Server) applyCaptionScale(v float64) {
	s.captionScaleMu.Lock()
	hook := s.captionScaleHook
	s.captionScaleMu.Unlock()
	if hook != nil {
		hook(v)
	}
}

func (s *Server) cacheAccessMode(mode string) {
	s.modeMu.Lock()
	changed := s.mode != mode
	s.mode, s.modeTime = mode, time.Now()
	hook := s.modeHook
	s.modeMu.Unlock()
	if changed && hook != nil {
		hook(mode)
	}
}

// cachedAccessMode never touches the network; the stats endpoint uses it.
func (s *Server) cachedAccessMode() string {
	s.modeMu.Lock()
	defer s.modeMu.Unlock()
	return s.mode
}

// ReclaimLoop polls the server metadata and, once the official event starts
// enforcing access keys, re-claims a token for every stored key that has none.
// Until then it does nothing, so early submissions stay unverified. The loop
// also keeps the access mode used by the submission gate fresh from startup.
func (s *Server) ReclaimLoop(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = 2 * time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		meta, err := setup.FetchMeta(s.server)
		if err == nil {
			s.cacheAccessMode(meta.Issuance.AccessMode)
			if meta.Issuance.AccessMode != "none" {
				pending := false
				for _, k := range s.store.Keys() {
					if k.Token == "" {
						pending = true
						break
					}
				}
				if pending {
					s.reclaimPending(meta.Issuance.AccessMode)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// reclaimPending exchanges every stored key that has no token yet.
func (s *Server) reclaimPending(mode string) {
	res, err := s.reclaimKeys()
	if err != nil {
		return
	}
	ok := 0
	for _, r := range res {
		if r.OK {
			ok++
		}
	}
	if len(res) > 0 {
		s.log.Printf("webui: reclaim mode=%s, %d/%d access keys issued a token", mode, ok, len(res))
	}
}

func (s *Server) handleLog(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.URL.Query().Get("token"))
	if raw == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请填写 token 或 Access Key"})
		return
	}
	secret, err := setup.ParseUUID(raw)
	keyMasked := ""
	if err != nil {
		// Not a token: treat the input as an Access Key and resolve the token it
		// was exchanged for, so the log box auto-detects both credential types.
		k, ok := s.store.FindKey(raw)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请输入有效的 token 或 Access Key"})
			return
		}
		if k.Token == "" {
			writeJSON(w, http.StatusOK, map[string]any{"found": false, "message": "该 Access Key 尚未换取 token"})
			return
		}
		keyMasked = setup.MaskToken(k.Key)
		secret, err = setup.ParseUUID(k.Token)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "该 Access Key 的 token 记录无效"})
			return
		}
	}
	view, ok := s.store.Snapshot(tokenID(secret))
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"found": false})
		return
	}
	resp := map[string]any{"found": true, "token": view}
	if keyMasked != "" {
		resp["key"] = keyMasked
	}
	if st, has := s.store.Stats(); has {
		bound, total := s.bot.Bound()
		resp["stats"] = map[string]any{
			"tokens":        total,
			"bound":         bound,
			"access_keys":   s.store.KeyCount(),
			"paints_ok":     st.PaintsOK,
			"paints_reject": st.PaintsReject,
			"version":       st.Version,
			"target_px":     st.TargetPx,
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	st, has := s.store.Stats()
	if !has {
		st = pb.Stats{}
	}
	bound, total := s.bot.Bound()
	poolAll, _ := s.bot.PoolSize()
	resp := map[string]any{
		"running":       true,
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
		"access_mode":   s.cachedAccessMode(),
		"board_url":     s.server,
	}
	for k, v := range runtimeMem() {
		resp[k] = v
	}
	writeJSON(w, http.StatusOK, resp)
}

// runtimeMem reports the Go heap and the process RSS so deployments can be
// checked for memory regressions without shell access. RSS is Linux-only and
// omitted elsewhere.
func runtimeMem() map[string]any {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	out := map[string]any{
		"heap_mb": int(ms.HeapAlloc >> 20),
		"sys_mb":  int(ms.Sys >> 20),
	}
	if data, err := os.ReadFile("/proc/self/statm"); err == nil {
		if f := strings.Fields(string(data)); len(f) > 1 {
			if pages, err := strconv.ParseUint(f[1], 10, 64); err == nil {
				out["rss_mb"] = int(pages * uint64(os.Getpagesize()) >> 20)
			}
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		return strings.TrimSpace(strings.Split(xff, ",")[0])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

type limiter struct {
	mu   sync.Mutex
	hits map[string]*hit
}

type hit struct {
	n     int
	reset time.Time
}

func newLimiter() *limiter {
	return &limiter{hits: make(map[string]*hit)}
}

// allow permits up to limit calls per rolling minute for one client.
func (l *limiter) allow(ip string, limit int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	h, ok := l.hits[ip]
	if !ok || now.After(h.reset) {
		l.hits[ip] = &hit{n: 1, reset: now.Add(time.Minute)}
		return true
	}
	if h.n >= limit {
		return false
	}
	h.n++
	return true
}
