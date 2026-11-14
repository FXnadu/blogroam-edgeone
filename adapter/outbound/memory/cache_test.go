package memory

import (
	"testing"
	"time"
)

func newTestCache(t *testing.T, maxEntries int, maxBytes int64, ttl time.Duration) (*Cache, *time.Time) {
	t.Helper()
	c := NewCache(maxEntries, maxBytes, ttl)
	now := time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	return c, &now
}

func TestCacheHitMissAndExpiry(t *testing.T) {
	c, now := newTestCache(t, 10, 1<<20, 45*time.Second)

	if _, ok := c.Get("k1"); ok {
		t.Fatal("empty cache should miss")
	}
	c.Put("k1", []byte("v1"), nil)
	if got, ok := c.Get("k1"); !ok || string(got) != "v1" {
		t.Fatalf("get = %q %v, want v1 true", got, ok)
	}

	*now = now.Add(46 * time.Second) // B-12-03：TTL 到期视为未命中
	if _, ok := c.Get("k1"); ok {
		t.Fatal("expired entry should miss")
	}
	if c.Len() != 0 {
		t.Fatalf("expired entry not removed: len=%d", c.Len())
	}
}

func TestCacheLRUEviction(t *testing.T) {
	c, _ := newTestCache(t, 3, 1<<20, time.Minute)
	c.Put("a", []byte("1"), nil)
	c.Put("b", []byte("2"), nil)
	c.Put("c", []byte("3"), nil)
	c.Get("a")                   // a 刷新为最近使用
	c.Put("d", []byte("4"), nil) // 容量满 → 淘汰最久未用的 b
	if _, ok := c.Get("b"); ok {
		t.Fatal("b should be evicted")
	}
	if _, ok := c.Get("a"); !ok {
		t.Fatal("a should survive (recently used)")
	}
	if c.Len() != 3 {
		t.Fatalf("len = %d, want 3", c.Len())
	}
}

func TestCacheByteLimitAndOversizedEntry(t *testing.T) {
	// E-12-08：单条超大响应直接不缓存。
	c, _ := newTestCache(t, 10, 30, time.Minute)
	c.Put("big", make([]byte, 15), nil)
	if _, ok := c.Get("big"); ok {
		t.Fatal("oversized entry should not be cached")
	}
	// 双上限：总字节超限时 LRU 淘汰。
	for i := 0; i < 5; i++ {
		c.Put(string(rune('a'+i)), []byte("123456789"), nil) // 每条 9B，上限 30B
	}
	if c.Len() > 3 {
		t.Fatalf("byte limit not enforced: len=%d", c.Len())
	}
}

func TestCacheInvalidateByPrefixAndTag(t *testing.T) {
	c, _ := newTestCache(t, 10, 1<<20, time.Minute)
	c.Put("feed1", []byte("x"), []string{"day:2026-11-14", "tag:go"})
	c.Put("feed2", []byte("y"), []string{"day:2026-11-13"})
	c.Put("search", []byte("z"), []string{"tag:go"})

	if n := c.InvalidateByDay("2026-11-14"); n != 1 {
		t.Fatalf("invalidateByDay removed %d, want 1", n)
	}
	if n := c.InvalidateByTag("go"); n != 1 {
		t.Fatalf("invalidateByTag removed %d, want 1", n)
	}
	if c.Len() != 1 {
		t.Fatalf("len = %d, want 1", c.Len())
	}
	if _, ok := c.Get("feed2"); !ok {
		t.Fatal("feed2 should survive")
	}
	if n := c.InvalidateAll(); n != 1 || c.Len() != 0 {
		t.Fatalf("invalidateAll removed %d, len=%d", n, c.Len())
	}
}
