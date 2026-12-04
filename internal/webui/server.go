package webui

import (
	"embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"paintboard/internal/pb"
	"paintboard/internal/setup"
)

//go:embed static
var staticFS embed.FS

// Server exposes the web UI and its JSON API.
type Server struct {
	store  *Store
	bot    *pb.Bot
	log    *log.Logger
	lim    *limiter
	fs     http.Handler
	server string
}

// NewServer wires the UI to a running bot. server is the paintboard base URL
// used to claim paint tokens from submitted access keys.
func NewServer(store *Store, bot *pb.Bot, logger *log.Logger, server string) (*Server, error) {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}
	return &Server{
		store:  store,
		bot:    bot,
		log:    logger,
		lim:    newLimiter(),
		fs:     http.FileServer(http.FS(sub)),
		server: strings.TrimRight(server, "/"),
	}, nil
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/tokens", s.handleSubmit)
	mux.HandleFunc("POST /api/claim", s.handleClaim)
	mux.HandleFunc("GET /api/log", s.handleLog)
	mux.HandleFunc("GET /api/stats", s.handleStats)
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
		results = append(results, s.addToken(secret))
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// addToken registers a parsed paint token with the bot and the store.
func (s *Server) addToken(secret [16]byte) submitResult {
	res := submitResult{Masked: Masked(secret)}
	if s.store.Exists(secret) {
		res.OK = true
		res.Status = "duplicate"
		res.Message = "该 token 已提交过"
		return res
	}
	if _, added := s.bot.AddToken(secret); !added {
		if s.store.Exists(secret) {
			res.OK = true
			res.Status = "duplicate"
			res.Message = "该 token 已提交过"
		} else {
			res.Status = "full"
			res.Message = "画布槽位已满"
		}
		return res
	}
	st := s.store.Add(secret)
	res.OK = true
	res.ID = st.ID
	res.Status = "queued"
	res.Message = "已加入绘制队列，稍后自动绑定"
	s.log.Printf("webui: token %s submitted", st.ID)
	return res
}

type claimRequest struct {
	UID       uint32 `json:"uid"`
	AccessKey string `json:"access_key"`
}

// handleClaim exchanges a Luogu uid + access key for a paint token and queues
// it, so official deployments never need raw tokens pasted into the page.
func (s *Server) handleClaim(w http.ResponseWriter, r *http.Request) {
	if !s.lim.allow(clientIP(r), 20) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "请求过于频繁，请稍后再试"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req claimRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
		return
	}
	if req.UID == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请填写洛谷 UID"})
		return
	}
	if strings.TrimSpace(req.AccessKey) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请填写 Access Key"})
		return
	}

	// Persist the access key first: even when the upstream refuses to issue a
	// token right now (the event has not started, or the key needs a retry),
	// the key is kept so it can be re-used to claim a token later.
	stored := s.store.AddKey(req.AccessKey, req.UID)

	secret, err := setup.ClaimTokenWithKey(s.server, req.UID, req.AccessKey)
	if err != nil {
		s.log.Printf("webui: claim uid=%d failed: %v", req.UID, err)
		res := submitResult{
			Masked:  setup.MaskToken(req.AccessKey),
			OK:      true,
			Status:  "stored",
			Message: "Access Key 已保存，但申请 token 失败：" + err.Error(),
		}
		writeJSON(w, http.StatusOK, map[string]any{"result": res, "stored": stored})
		return
	}
	raw := hex.EncodeToString(secret[:])
	res := s.addToken(secret)
	if stored {
		res.Message += "；Access Key 已单独保存"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"result":      res,
		"paint_token": raw,
		"stored":      stored,
	})
}

func (s *Server) handleLog(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.URL.Query().Get("token"))
	if raw == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请填写 token"})
		return
	}
	secret, err := setup.ParseUUID(raw)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "token 格式不正确"})
		return
	}
	view, ok := s.store.Snapshot(tokenID(secret))
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"found": false})
		return
	}
	resp := map[string]any{"found": true, "token": view}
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
	writeJSON(w, http.StatusOK, map[string]any{
		"running":       true,
		"tokens":        total,
		"bound":         bound,
		"access_keys":   s.store.KeyCount(),
		"paints_ok":     st.PaintsOK,
		"paints_reject": st.PaintsReject,
		"version":       st.Version,
		"target_px":     st.TargetPx,
	})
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
