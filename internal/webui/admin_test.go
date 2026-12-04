package webui

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"paintboard/internal/pb"
)

func TestAdminTestClaimBulk(t *testing.T) {
	logger := log.New(io.Discard, "", 0)
	store, err := NewStore(t.TempDir(), 8, 6, logger)
	if err != nil {
		t.Fatal(err)
	}
	tgt := pb.BuildTarget(8, 6, func(x, y int) (uint32, bool) { return pb.RGBA(0, 0, 0), true })
	bot := pb.New(pb.Config{Server: "https://example.invalid", Target: tgt, Logger: logger})

	mode := "none"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/meta":
			io.WriteString(w, `{"protocol":1,"board":{"width":8,"height":6},"issuance":{"access_mode":"`+mode+`"}}`)
		case "/api/paint-token":
			var req struct {
				UID uint32 `json:"uid"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			// One distinct token per uid, mirroring the real server.
			io.WriteString(w, fmt.Sprintf(`{"paint_token":"%032x"}`, req.UID))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	srv, err := NewServer(store, bot, logger, upstream.URL, "test-password")
	if err != nil {
		t.Fatal(err)
	}

	post := func(ip, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/admin/api/test-claim", strings.NewReader(body))
		r.RemoteAddr = ip
		w := httptest.NewRecorder()
		srv.handleAdminTestClaim(w, r)
		return w
	}

	if w := post("10.0.0.1:1", `{"count":2,"uid":100,"password":"test-password"}`); w.Code != http.StatusAccepted {
		t.Fatalf("start status = %d body=%s", w.Code, w.Body.String())
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := srv.testJob.snapshot()
		if !st.Running {
			if st.OK != 2 || st.Failed != 0 || st.Count != 2 || st.Done != 2 {
				t.Fatalf("job status = %+v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job did not finish: %+v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if store.TokenCount() != 2 {
		t.Fatalf("stored tokens = %d, want 2", store.TokenCount())
	}
	if _, n := bot.Bound(); n != 2 {
		t.Fatalf("active tokens = %d, want 2", n)
	}
	for _, tok := range store.PersistedTokens() {
		if tok.FromKey {
			t.Fatal("bulk-claimed tokens must not count as access-key tokens")
		}
	}

	// Bad counts and the formal phase are rejected before any claim.
	if w := post("10.0.0.2:1", `{"count":0,"uid":1,"password":"test-password"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("zero count = %d", w.Code)
	}
	mode = "key"
	if w := post("10.0.0.3:1", `{"count":1,"uid":1,"password":"test-password"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("non-test phase = %d body=%s", w.Code, w.Body.String())
	}
}
