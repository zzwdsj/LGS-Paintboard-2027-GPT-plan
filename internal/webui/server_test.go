package webui

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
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
	srv, err := NewServer(store, bot, logger, "https://example.invalid", "test-password")
	if err != nil {
		t.Fatal(err)
	}
	// The generic tests have no upstream metadata; pretend the official phase is
	// running so pasted tokens stay accepted.
	srv.cacheAccessMode("luogu")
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
		HeapMB  int  `json:"heap_mb"`
		SysMB   int  `json:"sys_mb"`
	}
	json.Unmarshal(w.Body.Bytes(), &resp)
	if !resp.Running {
		t.Fatal("stats should report running")
	}
	if resp.HeapMB <= 0 || resp.SysMB <= 0 {
		t.Fatalf("stats should carry memory figures: %+v", resp)
	}
	// Static assets are served from the embedded FS.
	if w := do(t, h, "GET", "/", ""); w.Code != http.StatusOK {
		t.Fatalf("index = %d", w.Code)
	}
}

func TestClaimWithAccessKey(t *testing.T) {
	logger := log.New(io.Discard, "", 0)
	store, err := NewStore(t.TempDir(), 8, 6, logger)
	if err != nil {
		t.Fatal(err)
	}
	tgt := pb.BuildTarget(8, 6, func(x, y int) (uint32, bool) { return pb.RGBA(0, 0, 0), true })
	bot := pb.New(pb.Config{Server: "https://example.invalid", Target: tgt, Logger: logger})

	spoken := tokenHex(0x7a)
	goodKey := strings.Repeat("A", 43)
	rejectedKey := strings.Repeat("B", 43)
	var gotUID uint32
	var gotKey string
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/paint-token" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			UID       uint32 `json:"uid"`
			AccessKey string `json:"access_key"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		calls++
		gotUID, gotKey = req.UID, req.AccessKey
		if req.AccessKey != goodKey {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"error":"BAD_ACCESS_KEY"}`)
			return
		}
		io.WriteString(w, `{"paint_token":"`+spoken+`"}`)
	}))
	defer upstream.Close()

	srv, err := NewServer(store, bot, logger, upstream.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	w := do(t, h, "POST", "/api/claim", `{"uid":12345,"access_key":"`+goodKey+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("claim status = %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Results []struct {
			submitResult
			PaintToken string `json:"paint_token"`
		} `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Results) != 1 {
		t.Fatalf("results = %+v", resp.Results)
	}
	if gotUID != 12345 || gotKey != goodKey {
		t.Fatalf("upstream saw uid=%d key=%q", gotUID, gotKey)
	}
	if !resp.Results[0].OK || resp.Results[0].Status != "queued" {
		t.Fatalf("claim result = %+v", resp.Results[0])
	}
	if resp.Results[0].PaintToken != spoken {
		t.Fatalf("paint_token = %q, want %q", resp.Results[0].PaintToken, spoken)
	}
	if !store.Exists(mustParse(t, spoken)) {
		t.Fatal("claimed token should be stored")
	}
	if store.KeyCount() != 1 {
		t.Fatalf("access keys = %d, want 1", store.KeyCount())
	}
	if _, total := bot.Bound(); total != 1 {
		t.Fatalf("bot tokens = %d, want 1", total)
	}

	// Missing access key is rejected before touching the upstream.
	if w := do(t, h, "POST", "/api/claim", `{"uid":1}`); w.Code != http.StatusBadRequest {
		t.Fatalf("missing key = %d", w.Code)
	}
	if w := do(t, h, "POST", "/api/claim", `{"access_key":"`+goodKey+`"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("missing uid = %d", w.Code)
	}
	// An upstream rejection still keeps the key for a later re-claim.
	w = do(t, h, "POST", "/api/claim", `{"uid":2,"access_key":"`+rejectedKey+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("bad key = %d body=%s", w.Code, w.Body.String())
	}
	if store.KeyCount() != 2 {
		t.Fatalf("access keys = %d, want 2", store.KeyCount())
	}
	if k, ok := store.FindKey(rejectedKey); !ok || !k.Invalid {
		t.Fatalf("rejected key should be marked invalid: %+v", k)
	}

	// A key that is not 43 Base64 characters is rejected locally: it never
	// reaches the upstream and is not stored. The valid one in the same batch
	// still goes through.
	validKey := strings.Repeat("C", 43)
	before := calls
	w = do(t, h, "POST", "/api/claim",
		`{"uid":3,"access_keys":["short-key","`+validKey+`"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("malformed batch = %d body=%s", w.Code, w.Body.String())
	}
	var malformed struct {
		Results []struct {
			submitResult
		} `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &malformed); err != nil {
		t.Fatal(err)
	}
	if len(malformed.Results) != 2 {
		t.Fatalf("malformed results = %+v", malformed.Results)
	}
	if malformed.Results[0].OK || !strings.Contains(malformed.Results[0].Message, "格式") {
		t.Fatalf("short key should be rejected locally: %+v", malformed.Results[0])
	}
	if !malformed.Results[1].OK {
		t.Fatalf("valid key in batch should still be claimed: %+v", malformed.Results[1])
	}
	if calls != before+1 {
		t.Fatalf("upstream calls = %d, want %d: malformed key must not be sent", calls, before+1)
	}
	if store.KeyCount() != 3 {
		t.Fatalf("access keys = %d, want 3", store.KeyCount())
	}

	// A batch of keys is accepted and answered in order.
	store2, err := NewStore(t.TempDir(), 8, 6, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	srv2, err := NewServer(store2, bot, log.New(io.Discard, "", 0), upstream.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	w = do(t, srv2.Handler(), "POST", "/api/claim",
		`{"uid":9,"access_keys":["`+goodKey+`","`+rejectedKey+`","`+goodKey+`"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("batch claim = %d body=%s", w.Code, w.Body.String())
	}
	var batch struct {
		Results []struct {
			OK         bool   `json:"ok"`
			Status     string `json:"status"`
			PaintToken string `json:"paint_token"`
		} `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &batch); err != nil {
		t.Fatal(err)
	}
	if len(batch.Results) != 2 {
		t.Fatalf("batch results = %+v", batch.Results)
	}
	if batch.Results[0].PaintToken != spoken || batch.Results[1].Status != "stored" {
		t.Fatalf("batch results = %+v", batch.Results)
	}
	if store2.KeyCount() != 2 {
		t.Fatalf("batch stored keys = %d, want 2", store2.KeyCount())
	}
}

// TestSubmitGatedByAccessMode checks the phase rule: the test phase only takes
// Access Keys, the official phase accepts pasted paint tokens again.
func TestSubmitGatedByAccessMode(t *testing.T) {
	logger := log.New(io.Discard, "", 0)
	spoken := tokenHex(0x6d)
	upstream := func(mode string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/meta":
				io.WriteString(w, `{"protocol":1,"board":{"width":8,"height":6},"issuance":{"access_mode":"`+mode+`"}}`)
			case "/api/paint-token":
				io.WriteString(w, `{"paint_token":"`+spoken+`"}`)
			default:
				http.NotFound(w, r)
			}
		}))
	}
	newServer := func(base string) (*Server, *Store, *pb.Bot) {
		t.Helper()
		store, err := NewStore(t.TempDir(), 8, 6, logger)
		if err != nil {
			t.Fatal(err)
		}
		tgt := pb.BuildTarget(8, 6, func(x, y int) (uint32, bool) { return pb.RGBA(0, 0, 0), true })
		bot := pb.New(pb.Config{Server: base, Target: tgt, Logger: logger})
		srv, err := NewServer(store, bot, logger, base, "")
		if err != nil {
			t.Fatal(err)
		}
		return srv, store, bot
	}

	// Test phase: raw tokens are rejected, Access Keys still work.
	testUp := upstream("none")
	defer testUp.Close()
	srv, _, bot := newServer(testUp.URL)
	h := srv.Handler()
	w := do(t, h, "POST", "/api/tokens", `{"tokens":["`+tokenHex(0x11)+`"]}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("test phase token submit = %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "Access Key") {
		t.Fatalf("test phase error should point at Access Keys: %s", w.Body.String())
	}
	var stats struct {
		AccessMode string `json:"access_mode"`
	}
	w = do(t, h, "GET", "/api/stats", "")
	json.Unmarshal(w.Body.Bytes(), &stats)
	if stats.AccessMode != "none" {
		t.Fatalf("stats access_mode = %q, want none", stats.AccessMode)
	}
	w = do(t, h, "POST", "/api/claim", `{"uid":321,"access_key":"`+strings.Repeat("D", 43)+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("claim in test phase = %d body=%s", w.Code, w.Body.String())
	}
	if _, total := bot.Bound(); total != 1 {
		t.Fatalf("claimed tokens = %d, want 1", total)
	}

	// Official phase: pasted tokens are accepted again.
	officialUp := upstream("luogu")
	defer officialUp.Close()
	srv, store, bot := newServer(officialUp.URL)
	h = srv.Handler()
	secret := tokenHex(0x22)
	w = do(t, h, "POST", "/api/tokens", `{"tokens":["`+secret+`"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("official phase token submit = %d body=%s", w.Code, w.Body.String())
	}
	if !store.Exists(mustParse(t, secret)) {
		t.Fatal("token should be stored in the official phase")
	}
	if _, total := bot.Bound(); total != 1 {
		t.Fatalf("tokens = %d, want 1", total)
	}
}

// TestKeysAndReclaim covers the stored-key listing and the re-claim flow used
// when the official event starts enforcing access keys.
func TestKeysAndReclaim(t *testing.T) {
	logger := log.New(io.Discard, "", 0)
	tgt := pb.BuildTarget(8, 6, func(x, y int) (uint32, bool) { return pb.RGBA(0, 0, 0), true })
	bot := pb.New(pb.Config{Server: "https://example.invalid", Target: tgt, Logger: logger})

	dir := t.TempDir()
	store, err := NewStore(dir, 8, 6, logger)
	if err != nil {
		t.Fatal(err)
	}

	// No keys yet.
	store.AddKey("key-one-abcdef", 11)
	store.AddKey("key-one-abcdef", 11) // duplicate is ignored
	if store.KeyCount() != 1 {
		t.Fatalf("keys = %d, want 1", store.KeyCount())
	}

	// Keys survive a restart so they can be re-used later.
	reloaded, err := NewStore(dir, 8, 6, logger)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.KeyCount() != 1 || reloaded.Keys()[0].UID != 11 {
		t.Fatalf("reloaded keys = %+v", reloaded.Keys())
	}

	spoken := tokenHex(0x5b)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/meta":
			io.WriteString(w, `{"protocol":1,"board":{"width":8,"height":6},"issuance":{"access_mode":"key"}}`)
		case "/api/paint-token":
			io.WriteString(w, `{"paint_token":"`+spoken+`"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	srv, err := NewServer(store, bot, logger, upstream.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	w := do(t, h, "GET", "/api/keys", "")
	if w.Code != http.StatusOK {
		t.Fatalf("keys status = %d", w.Code)
	}
	var list struct {
		Count int `json:"count"`
		Keys  []struct {
			Masked   string `json:"masked"`
			UID      string `json:"uid"`
			HasToken bool   `json:"has_token"`
		} `json:"keys"`
	}
	json.Unmarshal(w.Body.Bytes(), &list)
	if list.Count != 1 || len(list.Keys) != 1 || list.Keys[0].HasToken {
		t.Fatalf("keys = %+v", list)
	}
	if strings.Contains(list.Keys[0].Masked, "abcdef") {
		t.Fatalf("key should be masked, got %q", list.Keys[0].Masked)
	}
	if list.Keys[0].UID != "**" {
		t.Fatalf("uid should be masked, got %q", list.Keys[0].UID)
	}

	w = do(t, h, "POST", "/api/reclaim", "")
	if w.Code != http.StatusOK {
		t.Fatalf("reclaim status = %d body=%s", w.Code, w.Body.String())
	}
	var rec struct {
		Results []reclaimResult `json:"results"`
	}
	json.Unmarshal(w.Body.Bytes(), &rec)
	if len(rec.Results) != 1 || !rec.Results[0].OK {
		t.Fatalf("reclaim results = %+v", rec.Results)
	}
	if rec.Results[0].UID != "**" {
		t.Fatalf("reclaim uid should be masked, got %q", rec.Results[0].UID)
	}
	if !store.Exists(mustParse(t, spoken)) {
		t.Fatal("reclaimed token should be queued")
	}
	if _, total := bot.Bound(); total != 1 {
		t.Fatalf("bot tokens = %d, want 1", total)
	}
	// A second pass has nothing left to exchange.
	w = do(t, h, "POST", "/api/reclaim", "")
	json.Unmarshal(w.Body.Bytes(), &rec)
	if len(rec.Results) != 0 {
		t.Fatalf("second reclaim = %+v", rec.Results)
	}
}

// TestAdminAssets verifies the admin page and its static assets are served.
func TestAdminAssets(t *testing.T) {
	srv, _, _ := testServer(t)
	h := srv.Handler()

	w := do(t, h, "GET", "/admin", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "管理后台") {
		t.Fatalf("admin page = %d", w.Code)
	}
	for _, path := range []string{"/admin.css", "/admin.js"} {
		w := do(t, h, "GET", path, "")
		if w.Code != http.StatusOK || w.Body.Len() == 0 {
			t.Fatalf("%s = %d", path, w.Code)
		}
	}
	// The homepage carries the canvas position block.
	w = do(t, h, "GET", "/", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "当前画布位置") {
		t.Fatalf("index = %d", w.Code)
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

// TestAdminAuthAndPolicy covers login, the guarded admin API, token deletion
// and the runtime policy round trip.
func TestAdminAuthAndPolicy(t *testing.T) {
	srv, store, bot := testServer(t)
	h := srv.Handler()

	// The admin API is closed without a session.
	if w := do(t, h, "GET", "/admin/api/overview", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauth overview = %d", w.Code)
	}
	if w := do(t, h, "POST", "/admin/api/login", `{"password":"wrong"}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("bad login = %d", w.Code)
	}
	w := do(t, h, "POST", "/admin/api/login", `{"password":"test-password"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("login = %d body=%s", w.Code, w.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == adminCookie {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("login should set the admin cookie")
	}

	authed := func(method, target, body string) *httptest.ResponseRecorder {
		var r *http.Request
		if body == "" {
			r = httptest.NewRequest(method, target, nil)
		} else {
			r = httptest.NewRequest(method, target, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
		}
		r.AddCookie(cookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	// Session probe reflects the cookie.
	var sess struct {
		Authenticated bool `json:"authenticated"`
	}
	w = authed("GET", "/admin/api/session", "")
	json.Unmarshal(w.Body.Bytes(), &sess)
	if !sess.Authenticated {
		t.Fatalf("session = %s", w.Body.String())
	}

	// High-impact actions must re-check the admin password.
	if w := authed("POST", "/admin/api/relocate", "{}"); w.Code != http.StatusForbidden {
		t.Fatalf("relocate without password = %d", w.Code)
	}
	if w := authed("POST", "/admin/api/relocate", `{"password":"wrong"}`); w.Code != http.StatusForbidden {
		t.Fatalf("relocate with wrong password = %d", w.Code)
	}
	if w := authed("POST", "/admin/api/relocate", `{"password":"test-password"}`); w.Code != http.StatusOK {
		t.Fatalf("relocate = %d body=%s", w.Code, w.Body.String())
	}
	if w := authed("POST", "/admin/api/resize", `{"password":"wrong"}`); w.Code != http.StatusForbidden {
		t.Fatalf("resize with wrong password = %d", w.Code)
	}
	if w := authed("POST", "/admin/api/resize", `{"password":"test-password"}`); w.Code != http.StatusOK {
		t.Fatalf("resize = %d body=%s", w.Code, w.Body.String())
	}

	// Policy updates apply to the running bot and persist.
	w = authed("POST", "/admin/api/policy", `{"password":"test-password","max_tokens":7,"scale":2,"max_scale":5,"px_per_token":12,"move_every_sec":120,"move_bad_ratio":0.6,"move_step":16,"move_margin":4}`)
	if w.Code != http.StatusOK {
		t.Fatalf("policy = %d body=%s", w.Code, w.Body.String())
	}
	if p := bot.Policy(); p.MaxTokens != 7 || p.Scale != 2 || p.MaxScale != 5 || p.PxPerToken != 12 {
		t.Fatalf("policy = %+v", p)
	}
	saved, ok := store.LoadPolicy()
	if !ok || saved.MaxTokens != 7 || saved.MoveEverySec != 120 {
		t.Fatalf("saved policy = %+v ok=%v", saved, ok)
	}

	// Adding then deleting a token also drops it from the bot.
	secret := tokenHex(0x7e)
	w = authed("POST", "/admin/api/tokens", `{"tokens":["`+secret+`"]}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("admin add without password = %d body=%s", w.Code, w.Body.String())
	}
	w = authed("POST", "/admin/api/tokens", `{"password":"test-password","tokens":["`+secret+`"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("admin add = %d body=%s", w.Code, w.Body.String())
	}
	if _, total := bot.Bound(); total != 1 {
		t.Fatalf("bot tokens = %d", total)
	}
	var list struct {
		Tokens []TokenSummary `json:"tokens"`
		Count  int            `json:"count"`
	}
	w = authed("GET", "/admin/api/tokens", "")
	json.Unmarshal(w.Body.Bytes(), &list)
	if list.Count != 1 || len(list.Tokens) != 1 {
		t.Fatalf("admin tokens = %+v", list)
	}
	id := list.Tokens[0].ID
	if w := authed("DELETE", "/admin/api/tokens/item?id="+id, `{"password":"test-password"}`); w.Code != http.StatusOK {
		t.Fatalf("admin delete = %d body=%s", w.Code, w.Body.String())
	}
	if _, total := bot.Bound(); total != 0 {
		t.Fatalf("bot tokens after delete = %d", total)
	}
	if store.TokenCount() != 0 {
		t.Fatalf("store tokens after delete = %d", store.TokenCount())
	}

	// Access keys are listed with full values and can be deleted.
	store.AddKey("admin-visible-key", 42)
	var keyList struct {
		Keys []KeyDetail `json:"keys"`
	}
	w = authed("GET", "/admin/api/keys", "")
	json.Unmarshal(w.Body.Bytes(), &keyList)
	if len(keyList.Keys) != 1 || keyList.Keys[0].Key != "admin-visible-key" {
		t.Fatalf("admin keys = %+v", keyList)
	}
	// Lookup resolves both directions of the key <-> token mapping.
	claimed := tokenHex(0x5a)
	store.Add(mustParse(t, claimed))
	store.AddKey("lookup-key-abcdef", 77)
	store.MarkKeyClaimed("lookup-key-abcdef", claimed)

	var byKey credentialLookup
	w = authed("GET", "/admin/api/lookup?q=lookup-key-abcdef", "")
	if w.Code != http.StatusOK {
		t.Fatalf("lookup by key = %d body=%s", w.Code, w.Body.String())
	}
	json.Unmarshal(w.Body.Bytes(), &byKey)
	if !byKey.Found || byKey.Kind != "key" || byKey.Key == nil || byKey.Key.UID != 77 {
		t.Fatalf("lookup by key = %+v", byKey)
	}
	if byKey.Token == nil || byKey.Token.Token != claimed {
		t.Fatalf("lookup by key token = %+v", byKey.Token)
	}

	var byToken credentialLookup
	w = authed("GET", "/admin/api/lookup?q="+claimed, "")
	json.Unmarshal(w.Body.Bytes(), &byToken)
	if !byToken.Found || byToken.Kind != "token" || byToken.Token == nil || byToken.Token.Token != claimed {
		t.Fatalf("lookup by token = %+v", byToken)
	}
	if byToken.Key == nil || byToken.Key.Key != "lookup-key-abcdef" {
		t.Fatalf("lookup token -> key = %+v", byToken.Key)
	}

	var missing credentialLookup
	w = authed("GET", "/admin/api/lookup?q=nope", "")
	json.Unmarshal(w.Body.Bytes(), &missing)
	if missing.Found || missing.Kind != "unknown" {
		t.Fatalf("lookup missing = %+v", missing)
	}

	// The log endpoint accepts an Access Key and reports the matched key.
	w = do(t, h, "GET", "/api/log?token=lookup-key-abcdef", "")
	if w.Code != http.StatusOK {
		t.Fatalf("log by key = %d body=%s", w.Code, w.Body.String())
	}
	var keyLog struct {
		Found bool   `json:"found"`
		Key   string `json:"key"`
	}
	json.Unmarshal(w.Body.Bytes(), &keyLog)
	if !keyLog.Found || keyLog.Key != "look…cdef" {
		t.Fatalf("log by key = %+v", keyLog)
	}

	if w := authed("DELETE", "/admin/api/keys?key=admin-visible-key", `{"password":"test-password"}`); w.Code != http.StatusOK {
		t.Fatalf("delete key = %d", w.Code)
	}
	if store.KeyCount() != 1 {
		t.Fatalf("keys after delete = %d", store.KeyCount())
	}

	// Logout invalidates the session.
	if w := authed("POST", "/admin/api/logout", ""); w.Code != http.StatusOK {
		t.Fatalf("logout = %d", w.Code)
	}
	if w := authed("GET", "/admin/api/overview", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("overview after logout = %d", w.Code)
	}
}

// TestAdminAccessKeyVerifyAndPurge covers manual verification, the test-phase
// gate, manual invalid marking and deleting every invalid key.
func TestAdminAccessKeyVerifyAndPurge(t *testing.T) {
	logger := log.New(io.Discard, "", 0)
	goodKey := strings.Repeat("A", 43)
	badKey := strings.Repeat("B", 43)
	issued := tokenHex(0x42)
	newUpstream := func(mode string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/meta":
				io.WriteString(w, `{"protocol":1,"board":{"width":8,"height":6},"issuance":{"access_mode":"`+mode+`"}}`)
			case "/api/paint-token":
				var req struct {
					AccessKey string `json:"access_key"`
				}
				json.NewDecoder(r.Body).Decode(&req)
				if req.AccessKey != goodKey {
					w.WriteHeader(http.StatusForbidden)
					io.WriteString(w, `{"error":"BAD_ACCESS_KEY"}`)
					return
				}
				io.WriteString(w, `{"paint_token":"`+issued+`"}`)
			default:
				http.NotFound(w, r)
			}
		}))
	}
	newServer := func(base string) (*Server, *Store) {
		t.Helper()
		store, err := NewStore(t.TempDir(), 8, 6, logger)
		if err != nil {
			t.Fatal(err)
		}
		tgt := pb.BuildTarget(8, 6, func(x, y int) (uint32, bool) { return pb.RGBA(0, 0, 0), true })
		bot := pb.New(pb.Config{Server: base, Target: tgt, Logger: logger})
		srv, err := NewServer(store, bot, logger, base, "test-password")
		if err != nil {
			t.Fatal(err)
		}
		return srv, store
	}
	login := func(h http.Handler) *http.Cookie {
		t.Helper()
		w := do(t, h, "POST", "/admin/api/login", `{"password":"test-password"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("login = %d", w.Code)
		}
		for _, c := range w.Result().Cookies() {
			if c.Name == adminCookie {
				return c
			}
		}
		t.Fatal("login did not set the admin cookie")
		return nil
	}
	authed := func(h http.Handler, cookie *http.Cookie, method, target, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(cookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	officialUp := newUpstream("luogu")
	defer officialUp.Close()
	srv, store := newServer(officialUp.URL)
	h := srv.Handler()
	cookie := login(h)
	store.AddKey(goodKey, 1)
	store.AddKey(badKey, 2)

	// A key the official server rejects becomes invalid.
	w := authed(h, cookie, "POST", "/admin/api/keys/verify", `{"password":"test-password","key":"`+badKey+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("verify bad key = %d body=%s", w.Code, w.Body.String())
	}
	var verified struct {
		Result struct {
			OK      bool   `json:"ok"`
			Message string `json:"message"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &verified); err != nil {
		t.Fatal(err)
	}
	if verified.Result.OK || !strings.Contains(verified.Result.Message, "无效") {
		t.Fatalf("bad key result = %+v", verified.Result)
	}
	if k, ok := store.FindKey(badKey); !ok || !k.Invalid {
		t.Fatalf("bad key should be invalid after verify: %+v", k)
	}

	// A good key verifies and its token is recorded.
	w = authed(h, cookie, "POST", "/admin/api/keys/verify", `{"password":"test-password","key":"`+goodKey+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("verify good key = %d body=%s", w.Code, w.Body.String())
	}
	json.Unmarshal(w.Body.Bytes(), &verified)
	if !verified.Result.OK {
		t.Fatalf("good key result = %+v", verified.Result)
	}
	if k, _ := store.FindKey(goodKey); k.Token == "" || k.Invalid {
		t.Fatalf("good key should have a token and stay valid: %+v", k)
	}

	// While the event is in its test phase the official server ignores keys, so
	// manual verification is refused instead of pretending to check them.
	testUp := newUpstream("none")
	defer testUp.Close()
	srv2, store2 := newServer(testUp.URL)
	h2 := srv2.Handler()
	cookie2 := login(h2)
	store2.AddKey(goodKey, 3)
	w = authed(h2, cookie2, "POST", "/admin/api/keys/verify", `{"password":"test-password","key":"`+goodKey+`"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("verify in test phase = %d body=%s", w.Code, w.Body.String())
	}

	// Administrative invalid marking followed by deleting everything invalid.
	w = authed(h, cookie, "POST", "/admin/api/keys/invalid", `{"password":"test-password","key":"`+goodKey+`","invalid":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("mark invalid = %d body=%s", w.Code, w.Body.String())
	}
	w = authed(h, cookie, "POST", "/admin/api/keys/purge-invalid", `{"password":"test-password"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("purge invalid = %d body=%s", w.Code, w.Body.String())
	}
	var purged struct {
		Removed int `json:"removed"`
	}
	json.Unmarshal(w.Body.Bytes(), &purged)
	if purged.Removed != 2 || store.KeyCount() != 0 {
		t.Fatalf("purge removed=%d keys=%d, want 2 and 0", purged.Removed, store.KeyCount())
	}
}
