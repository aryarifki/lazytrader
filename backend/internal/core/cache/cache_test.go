package cache

import (
	"testing"
	"time"
)

func TestMemoryLRU_EvictionAndTTL(t *testing.T) {
	m := NewMemoryLRU(2)
	m.Set("k1", []byte("v1"), time.Minute)
	m.Set("k2", []byte("v2"), time.Minute)

	// Touch k1 so k2 becomes least-recently-used
	if v, ok := m.Get("k1"); !ok || string(v) != "v1" {
		t.Fatalf("expected k1=v1, got %q ok=%v", string(v), ok)
	}

	m.Set("k3", []byte("v3"), time.Minute)
	if _, ok := m.Get("k2"); ok {
		t.Fatalf("expected k2 to be evicted")
	}
	if _, ok := m.Get("k1"); !ok {
		t.Fatalf("expected k1 to remain")
	}

	m.Set("expired", []byte("old"), time.Millisecond)
	time.Sleep(5 * time.Millisecond)
	if _, ok := m.Get("expired"); ok {
		t.Fatalf("expected expired key to miss")
	}
}

func TestIsProtectedKey(t *testing.T) {
	cases := []struct {
		key  string
		want bool
	}{
		{"rate_limit:data:127.0.0.1", true},
		{"setting:require_login_full_feature", true},
		{"bandar_summary:BBCA", false},
		{"ipo_hunter_list", false},
	}
	for _, tc := range cases {
		if got := IsProtectedKey(tc.key); got != tc.want {
			t.Errorf("IsProtectedKey(%q) = %v, want %v", tc.key, got, tc.want)
		}
	}
}

func TestStoreKeyPrefixAndNilSafety(t *testing.T) {
	s := &Store{l1: NewMemoryLRU(8), prefix: "lt_parity:"}
	if got := s.key("bandar:BBCA"); got != "lt_parity:bandar:BBCA" {
		t.Fatalf("unexpected prefixed key: %q", got)
	}
	if got := IsProtectedKey("rate_limit:data:127.0.0.1"); !got {
		t.Fatalf("expected protected key check to return true")
	}
	var nilStore *Store
	if _, ok := nilStore.Get(t.Context(), "k"); ok {
		t.Fatalf("expected nil store Get to miss")
	}
}

func TestMemoryLRU_ByteLimitEviction(t *testing.T) {
	const limit = 1024
	m := NewMemoryLRUWithMaxBytes(limit)
	payload := make([]byte, 300)

	m.Set("a", payload, time.Minute)
	m.Set("b", payload, time.Minute)
	m.Set("c", payload, time.Minute)
	if m.Bytes() != 900 {
		t.Fatalf("bytes=%d want 900", m.Bytes())
	}
	// Touch a so b becomes LRU.
	if _, ok := m.Get("a"); !ok {
		t.Fatal("expected a hit")
	}
	// Inserting d (300B) pushes 1200B over limit -> oldest (b) evicted, a and c kept.
	m.Set("d", payload, time.Minute)
	if got := m.Bytes(); got > limit {
		t.Fatalf("bytes=%d exceeds limit %d", got, limit)
	}
	if _, ok := m.Get("b"); ok {
		t.Fatal("expected b evicted")
	}
	if _, ok := m.Get("a"); !ok {
		t.Fatal("expected a to survive")
	}

	// Oversized single entry is dropped, never stored, existing total unchanged.
	before := m.Bytes()
	m.Set("huge", make([]byte, limit+1), time.Minute)
	if _, ok := m.Get("huge"); ok {
		t.Fatal("expected oversized entry to be dropped")
	}
	if m.Bytes() != before {
		t.Fatalf("bytes changed on dropped entry: %d -> %d", before, m.Bytes())
	}

	// Update to larger value evicts older entries until under limit.
	m.Set("a", make([]byte, 800), time.Minute)
	if m.Bytes() > limit {
		t.Fatalf("bytes=%d exceeds limit %d after update", m.Bytes(), limit)
	}
}

func TestMemoryLRU_ByteLimitNeverExceeded(t *testing.T) {
	const limit = 32 * 1024
	m := NewMemoryLRUWithMaxBytes(limit)
	chunk := make([]byte, 1024)
	for i := 0; i < 200; i++ {
		m.Set(string(rune('A'+i%26))+string(rune('a'+i/26)), chunk, time.Minute)
		if got := m.Bytes(); got > limit {
			t.Fatalf("insert %d: bytes=%d exceeds limit %d", i, got, limit)
		}
	}
}

func TestStore_CacheHitMissSemanticsUnchanged(t *testing.T) {
	s := NewMemoryOnlyStore(32 << 20)
	ctx := t.Context()

	if _, ok := s.Get(ctx, "screener:list"); ok {
		t.Fatal("expected miss before Set")
	}
	payload := make([]byte, 335*1024)
	s.Set(ctx, "screener:list", payload, time.Minute)
	got, ok := s.Get(ctx, "screener:list")
	if !ok || len(got) != len(payload) {
		t.Fatalf("expected hit with %d bytes, got ok=%v len=%d", len(payload), ok, len(got))
	}
	s.Delete(ctx, "screener:list")
	if _, ok := s.Get(ctx, "screener:list"); ok {
		t.Fatal("expected miss after Delete")
	}
	s.Set(ctx, "short", []byte("x"), 5*time.Millisecond)
	time.Sleep(15 * time.Millisecond)
	if _, ok := s.Get(ctx, "short"); ok {
		t.Fatal("expected miss after TTL expiry")
	}
}
