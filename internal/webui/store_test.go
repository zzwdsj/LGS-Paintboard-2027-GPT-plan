package webui

import (
	"io"
	"log"
	"testing"

	"paintboard/internal/pb"
)

func testSecret(b byte) [16]byte {
	var s [16]byte
	for i := range s {
		s[i] = b
	}
	return s
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir(), 8, 6, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return s
}

func TestStoreAddAndSnapshot(t *testing.T) {
	s := newTestStore(t)
	secret := testSecret(0xab)
	if s.Exists(secret) {
		t.Fatal("token should not exist yet")
	}
	st := s.Add(secret)
	if st.ID != tokenID(secret) {
		t.Fatalf("id = %q", st.ID)
	}
	if !s.Exists(secret) {
		t.Fatal("token should exist")
	}
	if got := s.Add(secret); got != st {
		t.Fatal("second Add should return the same state")
	}

	s.OnBind(pb.BindEvent{Token: secret, Slot: 3, Status: pb.StatusOK})
	s.OnPaint(pb.PaintEvent{
		Token: secret, Slot: 3, Tick: 42, Idx: 9,
		Color: pb.RGBA(0xff, 0, 0), Status: pb.StatusOK,
	})

	view, ok := s.Snapshot(st.ID)
	if !ok {
		t.Fatal("Snapshot should find the token")
	}
	if view.Status != "bound" {
		t.Fatalf("status = %q, want bound", view.Status)
	}
	if view.Masked != Masked(secret) {
		t.Fatalf("masked = %q", view.Masked)
	}
	if view.W != 8 || view.H != 6 {
		t.Fatalf("size = %dx%d", view.W, view.H)
	}
	if len(view.Entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(view.Entries))
	}
	// Newest first.
	if view.Entries[0].Kind != "paint" || view.Entries[0].Idx != 9 || view.Entries[0].Text != "OK" {
		t.Fatalf("newest entry = %+v", view.Entries[0])
	}
	if view.Entries[1].Kind != "bind" || view.Entries[1].Slot != 3 {
		t.Fatalf("oldest entry = %+v", view.Entries[1])
	}
	if _, ok := s.Snapshot("missing"); ok {
		t.Fatal("Snapshot should not find an unknown id")
	}
}

func TestStoreBindFailureMarksInvalid(t *testing.T) {
	s := newTestStore(t)
	secret := testSecret(0x01)
	st := s.Add(secret)
	s.OnBind(pb.BindEvent{Token: secret, Slot: 0, Status: pb.StatusBadToken})
	view, _ := s.Snapshot(st.ID)
	if view.Status != "invalid" {
		t.Fatalf("status = %q, want invalid", view.Status)
	}
	if len(view.Entries) != 1 || view.Entries[0].Text != "BAD_PAINT_TOKEN" {
		t.Fatalf("entries = %+v", view.Entries)
	}
}

func TestStoreDeleteInvalidKeyTokens(t *testing.T) {
	s := newTestStore(t)
	valid := testSecret(0x11)
	dead := testSecret(0x12)
	manualDead := testSecret(0x13)
	queued := testSecret(0x14)
	s.AddWithSource(valid, true)
	s.AddWithSource(dead, true)
	s.AddWithSource(manualDead, false)
	s.AddWithSource(queued, true)
	s.OnBind(pb.BindEvent{Token: valid, Status: pb.StatusOK})
	s.OnBind(pb.BindEvent{Token: dead, Status: pb.StatusBadToken})
	s.OnBind(pb.BindEvent{Token: manualDead, Status: pb.StatusBadToken})

	removed := s.DeleteInvalidKeyTokens()
	if len(removed) != 1 || removed[0] != dead {
		t.Fatalf("removed = %v, want only the invalid access-key token", removed)
	}
	if s.Exists(dead) {
		t.Fatal("invalid access-key token is still stored")
	}
	if !s.Exists(valid) || !s.Exists(manualDead) || !s.Exists(queued) {
		t.Fatal("purge removed a token it should keep")
	}
	if again := s.DeleteInvalidKeyTokens(); len(again) != 0 {
		t.Fatalf("second purge removed %d tokens", len(again))
	}
}

func TestStoreUnknownEventsIgnored(t *testing.T) {
	s := newTestStore(t)
	s.OnBind(pb.BindEvent{Token: testSecret(0x55), Status: pb.StatusOK})
	s.OnPaint(pb.PaintEvent{Token: testSecret(0x55), Status: pb.StatusOK})
	if len(s.order) != 0 {
		t.Fatalf("store should stay empty, has %d tokens", len(s.order))
	}
}

func TestStoreEntryCap(t *testing.T) {
	s := newTestStore(t)
	secret := testSecret(0x22)
	st := s.Add(secret)
	for i := 0; i < entryCap+50; i++ {
		s.OnPaint(pb.PaintEvent{Token: secret, Status: pb.StatusOK})
	}
	view, _ := s.Snapshot(st.ID)
	if len(view.Entries) != entryCap {
		t.Fatalf("entries = %d, want %d", len(view.Entries), entryCap)
	}
}

func TestStorePersistence(t *testing.T) {
	dir := t.TempDir()
	logger := log.New(io.Discard, "", 0)
	s, err := NewStore(dir, 8, 6, logger)
	if err != nil {
		t.Fatal(err)
	}
	secret := testSecret(0x7f)
	s.Add(secret)
	s.OnBind(pb.BindEvent{Token: secret, Slot: 1, Status: pb.StatusOK})
	s.OnPaint(pb.PaintEvent{Token: secret, Slot: 1, Idx: 2, Status: pb.StatusOK})
	s.Flush()

	again, err := NewStore(dir, 8, 6, logger)
	if err != nil {
		t.Fatal(err)
	}
	persisted := again.Persisted()
	if len(persisted) != 1 || persisted[0] != secret {
		t.Fatalf("persisted = %v", persisted)
	}
	view, ok := again.Snapshot(tokenID(secret))
	if !ok {
		t.Fatal("token should reload")
	}
	if len(view.Entries) != 2 {
		t.Fatalf("reloaded entries = %d, want 2", len(view.Entries))
	}
	// Status is restored from the log file, not the registry.
	if view.Status != "queued" {
		t.Fatalf("reloaded status = %q", view.Status)
	}
}

func TestStoreLoadsLogsLazily(t *testing.T) {
	dir := t.TempDir()
	logger := log.New(io.Discard, "", 0)
	s, err := NewStore(dir, 8, 6, logger)
	if err != nil {
		t.Fatal(err)
	}
	secret := testSecret(0x31)
	s.Add(secret)
	s.OnPaint(pb.PaintEvent{Token: secret, Slot: 1, Idx: 2, Status: pb.StatusOK})
	s.Flush()

	again, err := NewStore(dir, 8, 6, logger)
	if err != nil {
		t.Fatal(err)
	}
	st := again.byID[tokenID(secret)]
	if st == nil {
		t.Fatal("token should reload")
	}
	if st.loaded || len(st.Entries) != 0 {
		t.Fatalf("log loaded eagerly: loaded=%v entries=%d", st.loaded, len(st.Entries))
	}
	if sum := again.Tokens(); len(sum) != 1 || sum[0].Entries != -1 {
		t.Fatalf("summary = %+v, want an unknown entry count", sum)
	}

	view, ok := again.Snapshot(tokenID(secret))
	if !ok || len(view.Entries) != 1 {
		t.Fatalf("snapshot = %v entries=%d, want 1", ok, len(view.Entries))
	}
	if !st.loaded {
		t.Fatal("snapshot should load the log")
	}
	if got := again.Tokens()[0].Entries; got != 1 {
		t.Fatalf("entries after load = %d, want 1", got)
	}

	// A new record on a lazily loaded token must keep the persisted history.
	again.OnPaint(pb.PaintEvent{Token: secret, Slot: 1, Idx: 3, Status: pb.StatusOK})
	again.Flush()
	third, err := NewStore(dir, 8, 6, logger)
	if err != nil {
		t.Fatal(err)
	}
	view, _ = third.Snapshot(tokenID(secret))
	if len(view.Entries) != 2 {
		t.Fatalf("entries after append = %d, want 2", len(view.Entries))
	}
}

func TestPlacementPersists(t *testing.T) {
	dir := t.TempDir()
	logger := log.New(io.Discard, "", 0)
	s, err := NewStore(dir, 8, 6, logger)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.LoadPlacement(); ok {
		t.Fatal("a fresh store should not have a placement")
	}
	if err := s.SavePlacement(150, 411); err != nil {
		t.Fatal(err)
	}
	again, err := NewStore(dir, 8, 6, logger)
	if err != nil {
		t.Fatal(err)
	}
	x, y, ok := again.LoadPlacement()
	if !ok || x != 150 || y != 411 {
		t.Fatalf("placement = (%d,%d), ok=%v; want (150,411)", x, y, ok)
	}
}

func TestPersistedTokensPreferAccessKey(t *testing.T) {
	dir := t.TempDir()
	logger := log.New(io.Discard, "", 0)
	s, err := NewStore(dir, 8, 6, logger)
	if err != nil {
		t.Fatal(err)
	}
	manual1, manual2, keyTok := testSecret(1), testSecret(2), testSecret(3)
	s.Add(manual1)
	s.Add(manual2)
	s.AddWithSource(keyTok, true)
	s.Flush()

	check := func(s *Store) {
		t.Helper()
		list := s.PersistedTokens()
		if len(list) != 3 {
			t.Fatalf("persisted = %d, want 3", len(list))
		}
		if !list[0].FromKey || list[0].Secret != keyTok {
			t.Fatalf("first persisted = %+v, want access-key token", list[0])
		}
		if list[1].FromKey || list[2].FromKey {
			t.Fatalf("manual tokens marked from key: %+v", list)
		}
	}
	check(s)

	again, err := NewStore(dir, 8, 6, logger)
	if err != nil {
		t.Fatal(err)
	}
	check(again)
	if !again.Exists(keyTok) || again.TokenCount() != 3 {
		t.Fatal("access-key source should survive a reload")
	}
}

func TestStoreMasked(t *testing.T) {
	secret := testSecret(0x00)
	got := Masked(secret)
	if got != "0000…0000" {
		t.Fatalf("Masked = %q", got)
	}
}

func TestMaskUID(t *testing.T) {
	cases := map[uint32]string{
		1:       "*",
		12:      "**",
		123:     "1*3",
		1234:    "1**4",
		12345:   "12*45",
		123456:  "12**56",
		1234567: "12***67",
	}
	for uid, want := range cases {
		if got := MaskUID(uid); got != want {
			t.Errorf("MaskUID(%d) = %q, want %q", uid, got, want)
		}
	}
}

func TestParseToken(t *testing.T) {
	if _, err := parseToken("zz"); err == nil {
		t.Fatal("expected error for bad hex")
	}
	secret := testSecret(0x11)
	if _, err := parseToken("1111"); err == nil {
		t.Fatal("expected error for short token")
	}
	got, err := parseToken("11111111111111111111111111111111")
	if err != nil {
		t.Fatal(err)
	}
	if got != secret {
		t.Fatalf("parsed = %x", got)
	}
}
