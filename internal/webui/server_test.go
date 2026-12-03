package webui

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"paintboard/internal/pb"
)

func testServer(t *testing.T) (*Server, *Store, *pb.Bot) {
	t.Helper()
	logger := log.New(io.Discard, "", 0)
	store, err := NewStore(t.TempDir(), 8, 6, logger)
	if err != nil {
		t.Fatal(err)
	}
	tgt := pb.BuildTarget(8, 6, func(x, y int) (uint32, bool) { return pb.RGBA(0, 0, 0), true })
	bot := pb.New(pb.Config{Server: "https://example.invalid", Target: tgt, Logger: logger})
	srv, err := NewServer(store, bot, logger)
	if err != nil {
		t.Fatal(err)
	}
	return srv, store, bot
}

func do(t *testing.T, h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func tokenHex(b byte) string {
	var s [16]byte
	for i := range s {
		s[i] = b
	}
	return hex.EncodeToString(s[:])
}

func TestSubmitAndLog(t *testing.T) {
	srv, store, bot := testServer(t)
	h := srv.Handler()
	secret := tokenHex(0x3c)

	w := do(t, h, "POST", "/api/tokens", `{"tokens":["`+secret+`"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("submit status = %d body=%s", w.Code, w.Body.String())
	}
	var sub struct {
		Results []submitResult `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &sub); err != nil {
		t.Fatal(err)
	}
	if len(sub.Results) != 1 || !sub.Results[0].OK || sub.Results[0].Status != "queued" {
		t.Fatalf("results = %+v", sub.Results)
	}
	id := sub.Results[0].ID
	if id == "" {
		t.Fatal("submit result should carry an id")
	}

	// The bot must know the token and the store must be able to find it.
	if bound, total := bot.Bound(); total != 1 {
		t.Fatalf("bot tokens = %d (%d bound), want 1", total, bound)
	}
	if !store.Exists(mustParse(t, secret)) {
		t.Fatal("store should contain the token")
	}

	// Append a bind + paint so the log has content.
	ev := mustParse(t, secret)
	store.OnBind(pb.BindEvent{Token: ev, Slot: 0, Status: pb.StatusOK})
	store.OnPaint(pb.PaintEvent{Token: ev, Slot: 0, Tick: 7, Idx: 1, Status: pb.StatusOK})
	store.SetStats(pb.Stats{PaintsOK: 5, PaintsReject: 1, Version: 3, TargetPx: 48})

	w = do(t, h, "GET", "/api/log?token="+secret, "")
	if w.Code != http.StatusOK {
		t.Fatalf("log status = %d body=%s", w.Code, w.Body.String())
	}
	var logResp struct {
		Found bool      `json:"found"`
		Token tokenView `json:"token"`
		Stats struct {
			Tokens   int    `json:"tokens"`
			Bound    int    `json:"bound"`
			PaintsOK uint64 `json:"paints_ok"`
			TargetPx int    `json:"target_px"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &logResp); err != nil {
		t.Fatal(err)
	}
	if !logResp.Found {
		t.Fatalf("log not found: %s", w.Body.String())
	}
	if logResp.Token.ID != id || logResp.Token.Status != "bound" {
		t.Fatalf("token view = %+v", logResp.Token)
	}
	if len(logResp.Token.Entries) != 2 || logResp.Token.Entries[0].Kind != "paint" {
		t.Fatalf("entries = %+v", logResp.Token.Entries)
	}
	if logResp.Stats.Tokens != 1 || logResp.Stats.PaintsOK != 5 {
		t.Fatalf("stats = %+v", logResp.Stats)
	}

	// Duplicate submission is acknowledged without adding a second token.
	w = do(t, h, "POST", "/api/tokens", `{"token":"`+secret+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("duplicate status = %d", w.Code)
	}
	var dup struct {
		Results []submitResult `json:"results"`
	}
	json.Unmarshal(w.Body.Bytes(), &dup)
	if len(dup.Results) != 1 || !dup.Results[0].OK || dup.Results[0].Status != "duplicate" {
		t.Fatalf("duplicate result = %+v", dup.Results)
	}
	bound, total := bot.Bound()
	if total != 1 || bound != 0 {
		t.Fatalf("bot tokens = %d (%d bound), want 1", total, bound)
	}
}

func TestSubmitValidation(t *testing.T) {
	srv, _, _ := testServer(t)
	h := srv.Handler()

	w := do(t, h, "POST", "/api/tokens", `{"tokens":[]}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("empty submit = %d", w.Code)
	}
	w = do(t, h, "POST", "/api/tokens", `not json`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad json submit = %d", w.Code)
	}

	w = do(t, h, "POST", "/api/tokens", `{"tokens":["nope"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("invalid token submit = %d", w.Code)
	}
	var res struct {
		Results []submitResult `json:"results"`
	}
	json.Unmarshal(w.Body.Bytes(), &res)
	if len(res.Results) != 1 || res.Results[0].OK || res.Results[0].Status != "invalid" {
		t.Fatalf("results = %+v", res.Results)
	}

	// Dashed UUIDs are accepted.
	dashed := "3c3c3c3c-3c3c-3c3c-3c3c-3c3c3c3c3c3c"
	w = do(t, h, "POST", "/api/tokens", `{"token":"`+dashed+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("dashed submit = %d", w.Code)
	}
	json.Unmarshal(w.Body.Bytes(), &res)
	if len(res.Results) != 1 || !res.Results[0].OK || res.Results[0].Status != "queued" {
		t.Fatalf("dashed results = %+v", res.Results)
	}
}

func TestLogValidation(t *testing.T) {
	srv, _, _ := testServer(t)
	h := srv.Handler()

	if w := do(t, h, "GET", "/api/log", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("missing token = %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/log?token=xyz", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("bad token = %d", w.Code)
	}
	w := do(t, h, "GET", "/api/log?token="+tokenHex(0x99), "")
	if w.Code != http.StatusOK {
		t.Fatalf("unknown token = %d", w.Code)
	}
	var resp struct {
		Found bool `json:"found"`
	}
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Found {
		t.Fatal("unknown token should not be found")
	}
}

func TestStatsEndpoint(t *testing.T) {
	srv, _, _ := testServer(t)
	h := srv.Handler()
	w := do(t, h, "GET", "/api/stats", "")
	if w.Code != http.StatusOK {
		t.Fatalf("stats = %d", w.Code)
	}
	var resp struct {
		Running bool `json:"running"`
	}
	json.Unmarshal(w.Body.Bytes(), &resp)
	if !resp.Running {
		t.Fatal("stats should report running")
	}
	// Static assets are served from the embedded FS.
	if w := do(t, h, "GET", "/", ""); w.Code != http.StatusOK {
		t.Fatalf("index = %d", w.Code)
	}
	w = do(t, h, "GET", "/style.css", "")
	if w.Code != http.StatusOK {
		t.Fatalf("style = %d", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("cache-control = %q, want no-cache", got)
	}
}

func mustParse(t *testing.T, s string) [16]byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	var out [16]byte
	copy(out[:], b)
	return out
}

// TestSubmitAcceptsCommonFormats covers the token presentations users paste in:
// uppercase hex, dashed UUIDs, surrounding whitespace and duplicates.
func TestSubmitAcceptsCommonFormats(t *testing.T) {
	srv, store, bot := testServer(t)
	h := srv.Handler()
	secret := tokenHex(0x4d)
	upper := strings.ToUpper(secret)
	dashed := secret[:8] + "-" + secret[8:12] + "-" + secret[12:16] + "-" + secret[16:20] + "-" + secret[20:]
	body := `{"tokens":[" ` + upper + ` ","` + dashed + `","zzzz"]}`

	w := do(t, h, "POST", "/api/tokens", body)
	if w.Code != http.StatusOK {
		t.Fatalf("submit status = %d body=%s", w.Code, w.Body.String())
	}
	var res struct {
		Results []submitResult `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 3 {
		t.Fatalf("results = %+v", res.Results)
	}
	if res.Results[0].Status != "queued" {
		t.Fatalf("uppercase token = %+v", res.Results[0])
	}
	if res.Results[1].Status != "duplicate" {
		t.Fatalf("dashed token should be a duplicate = %+v", res.Results[1])
	}
	if res.Results[2].OK || res.Results[2].Status != "invalid" {
		t.Fatalf("bad token = %+v", res.Results[2])
	}
	if !store.Exists(mustParse(t, secret)) {
		t.Fatal("normalized token should be stored")
	}
	if _, total := bot.Bound(); total != 1 {
		t.Fatalf("bot tokens = %d, want 1", total)
	}
}

func TestSubmitTooManyTokens(t *testing.T) {
	srv, _, _ := testServer(t)
	h := srv.Handler()
	list := make([]string, 21)
	for i := range list {
		list[i] = tokenHex(byte(i + 1))
	}
	payload, _ := json.Marshal(map[string]any{"tokens": list})
	w := do(t, h, "POST", "/api/tokens", string(payload))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("21 tokens = %d, want 400", w.Code)
	}
	// Exactly 20 is the documented limit and must pass.
	w = do(t, h, "POST", "/api/tokens", buildBatch(t, list[:20]))
	if w.Code != http.StatusOK {
		t.Fatalf("20 tokens = %d body=%s", w.Code, w.Body.String())
	}
}

func buildBatch(t *testing.T, list []string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"tokens": list})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSubmitRateLimitByXForwardedFor(t *testing.T) {
	srv, _, _ := testServer(t)
	h := srv.Handler()
	post := func() int {
		r := httptest.NewRequest("POST", "/api/tokens", strings.NewReader(`{"tokens":[]}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Forwarded-For", "203.0.113.9, 10.0.0.1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := 0; i < 60; i++ {
		if code := post(); code != http.StatusBadRequest {
			t.Fatalf("request %d = %d, want 400", i+1, code)
		}
	}
	if code := post(); code != http.StatusTooManyRequests {
		t.Fatalf("request 61 = %d, want 429", code)
	}
	// A different client address is unaffected.
	r := httptest.NewRequest("POST", "/api/tokens", strings.NewReader(`{"tokens":[]}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Forwarded-For", "198.51.100.7")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("other client = %d, want 400", w.Code)
	}
}

func TestLogLookupNormalizesToken(t *testing.T) {
	srv, store, _ := testServer(t)
	h := srv.Handler()
	secret := tokenHex(0x6a)
	dashed := secret[:8] + "-" + secret[8:12] + "-" + secret[12:16] + "-" + secret[16:20] + "-" + secret[20:]
	w := do(t, h, "POST", "/api/tokens", `{"token":"`+dashed+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("submit status = %d", w.Code)
	}
	store.OnBind(pb.BindEvent{Token: mustParse(t, secret), Slot: 2, Status: pb.StatusOK})

	w = do(t, h, "GET", "/api/log?token="+strings.ToUpper(dashed), "")
	if w.Code != http.StatusOK {
		t.Fatalf("log status = %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Found bool      `json:"found"`
		Token tokenView `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Found || resp.Token.Status != "bound" || len(resp.Token.Entries) != 1 {
		t.Fatalf("log resp = %+v", resp)
	}
}

func TestConcurrentSubmitSameToken(t *testing.T) {
	srv, store, bot := testServer(t)
	h := srv.Handler()
	secret := tokenHex(0x5e)
	const n = 8
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := httptest.NewRecorder()
			r := httptest.NewRequest("POST", "/api/tokens", strings.NewReader(`{"token":"`+secret+`"}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Forwarded-For", "203.0.113."+string(rune('1'+i)))
			h.ServeHTTP(w, r)
			codes[i] = w.Code
		}(i)
	}
	wg.Wait()
	for i, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("request %d = %d", i, code)
		}
	}
	if _, total := bot.Bound(); total != 1 {
		t.Fatalf("bot tokens = %d, want 1", total)
	}
	if !store.Exists(mustParse(t, secret)) {
		t.Fatal("token should be stored once")
	}
}
