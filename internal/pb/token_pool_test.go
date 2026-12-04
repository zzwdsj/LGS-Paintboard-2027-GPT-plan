package pb

import (
	"io"
	"log"
	"testing"
)

func poolTestSecret(b byte) [16]byte {
	var s [16]byte
	for i := range s {
		s[i] = b
	}
	return s
}

func newPoolTestBot() *Bot {
	tgt := BuildTarget(4, 4, func(x, y int) (uint32, bool) { return 1, true })
	return New(Config{Target: tgt, Logger: log.New(io.Discard, "", 0)})
}

func TestActivePoolPrefersAccessKeyTokens(t *testing.T) {
	b := newPoolTestBot()
	manual1, manual2, manual3 := poolTestSecret(1), poolTestSecret(2), poolTestSecret(3)
	key1, key2 := poolTestSecret(4), poolTestSecret(5)

	b.SetPolicy(Policy{MaxTokens: 2})
	b.AddTokenFrom(manual1, false)
	b.AddTokenFrom(manual2, false)
	b.AddTokenFrom(manual3, false)

	// No key token yet: the first two manual tokens use the two slots.
	if _, n := b.Bound(); n != 2 {
		t.Fatalf("active tokens = %d, want 2", n)
	}
	if !b.Active(manual1) || !b.Active(manual2) || b.Active(manual3) {
		t.Fatal("unexpected manual token selection")
	}

	// Key tokens jump ahead even though they were submitted last.
	b.AddTokenFrom(key1, true)
	if !b.Active(key1) || b.Active(manual2) {
		t.Fatal("key token should displace the newest manual token")
	}
	b.AddTokenFrom(key2, true)
	if !b.Active(key1) || !b.Active(key2) {
		t.Fatal("both key tokens should be active")
	}
	if b.Active(manual1) || b.Active(manual2) || b.Active(manual3) {
		t.Fatal("manual tokens should be queued while key tokens fill the pool")
	}
	if all, active := b.PoolSize(); all != 5 || active != 2 {
		t.Fatalf("pool = %d/%d, want 5/2", active, all)
	}

	// Raising the limit promotes queued tokens in submission order after the
	// key tokens.
	b.SetPolicy(Policy{MaxTokens: 4})
	for _, s := range [][16]byte{key1, key2, manual1, manual2} {
		if !b.Active(s) {
			t.Fatalf("token %x should be active", s[0])
		}
	}
	if b.Active(manual3) {
		t.Fatal("manual3 should still be queued")
	}

	// Removing a key token frees its slot for the next manual token.
	b.RemoveToken(key1)
	if b.Active(key1) {
		t.Fatal("removed token should be inactive")
	}
	if !b.Active(manual3) {
		t.Fatal("manual3 should be promoted after removal")
	}
}

func TestNewConfigTokensRespectLimit(t *testing.T) {
	tgt := BuildTarget(4, 4, func(x, y int) (uint32, bool) { return 1, true })
	b := New(Config{
		Target:    tgt,
		Logger:    log.New(io.Discard, "", 0),
		Tokens:    [][16]byte{poolTestSecret(1), poolTestSecret(2), poolTestSecret(3)},
		MaxTokens: 1,
	})
	if _, n := b.Bound(); n != 1 {
		t.Fatalf("active tokens = %d, want 1", n)
	}
	if all, active := b.PoolSize(); all != 3 || active != 1 {
		t.Fatalf("pool = %d/%d, want 3/1", active, all)
	}
}
