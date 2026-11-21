package httpapi

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeCacheCounting 统计 Put/Get 次数的内存缓存（接口与 memory.Cache 同形）。
// 加锁是为了并发未命中合并的单测（多个请求同时进中间件）。
type fakeCacheCounting struct {
	mu    sync.Mutex
	store map[string]entry
	puts  int
	gets  int
}

type entry struct {
	body  []byte
	tags  []string
	stamp time.Time
}

func (c *fakeCacheCounting) Get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gets++
	if e, ok := c.store[key]; ok && time.Now().After(e.stamp) {
		delete(c.store, key)
		return nil, false
	}
	e, ok := c.store[key]
	return e.body, ok
}

func (c *fakeCacheCounting) Put(key string, body []byte, tags []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.puts++
	c.store[key] = entry{body: body, tags: tags, stamp: time.Now().Add(time.Minute)}
}

func (c *fakeCacheCounting) invalidateAll() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(c.store)
	c.store = map[string]entry{}
	return n
}

func TestCacheMiddlewareHitAndTaggedPut(t *testing.T) {
	cache := &fakeCacheCounting{store: map[string]entry{}}

	// 复用 server 的中间件链：直接构造 server 并取其 cacheMiddleware。
	stub := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"items":[]}`))
	})
	s := &server{deps: Deps{Options: DefaultOptions(), Cache: cache}}
	wrapped := s.cacheMiddleware(stub)

	ts := httptest.NewServer(wrapped)
	defer ts.Close()

	// 第一次：miss，回源并缓存。
	resp, err := http.Get(ts.URL + "/api/v1/feed?tag=go&limit=30&cursor=")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if cache.puts != 1 {
		t.Fatalf("puts = %d, want 1", cache.puts)
	}
	// key 归一：空 cursor 不进 key，参数顺序无关。
	if _, ok := cache.store["GET /api/v1/feed?limit=30&tag=go"]; !ok {
		t.Fatalf("normalized key missing: %v", keysOf(cache))
	}
	// 登记标签：path:feed + day:* + tag:go。
	e := cache.store["GET /api/v1/feed?limit=30&tag=go"]
	if !hasPrefix(e.tags, "path:feed") || !hasPrefix(e.tags, "tag:go") || !hasPrefix(e.tags, "day:") {
		t.Fatalf("tags = %v", e.tags)
	}

	// 第二次相同请求：命中，X-Cache: hit。
	resp, err = http.Get(ts.URL + "/api/v1/feed?tag=go&limit=30")
	if err != nil {
		t.Fatalf("get again: %v", err)
	}
	resp.Body.Close()
	if resp.Header.Get("X-Cache") != "hit" {
		t.Fatal("second identical request should hit cache")
	}
	if cache.puts != 1 {
		t.Fatalf("puts after hit = %d, want 1", cache.puts)
	}
}

func TestCacheMiddlewareSkipsNonWhitelist(t *testing.T) {
	cache := &fakeCacheCounting{store: map[string]entry{}}
	s := &server{deps: Deps{Options: DefaultOptions(), Cache: cache}}
	var hit bool
	wrapped := s.cacheMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		w.WriteHeader(http.StatusOK)
	}))
	ts := httptest.NewServer(wrapped)
	defer ts.Close()

	// E-12-06：用户态端点一律不缓存，直接透传。
	for _, path := range []string{
		"/api/v1/auth/me", "/api/v1/notifications", "/api/v1/admin/stats",
		"/api/v1/following", "/api/v1/following/articles", "/api/v1/following/b1",
		"/api/v1/blocks", "/api/v1/blocks/b1", // F-14 隐藏清单也是用户态
	} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("get %s: %v", path, err)
		}
		resp.Body.Close()
	}
	if !hit {
		t.Fatal("handler should be invoked")
	}
	if cache.puts != 0 || cache.gets != 0 {
		t.Fatalf("non-whitelist touched cache: puts=%d gets=%d", cache.puts, cache.gets)
	}
}

func TestCacheKeyIgnoresIrrelevantParams(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/search?q=go+lang&tag=&limit=30&foo=1", nil)
	got := cacheKey(r)
	// cursor/tag 为空被 TrimSpace 后忽略；q 的 "+" 解码为空格再 trim；无关参数不进 key。
	want := "GET /api/v1/search?limit=30&q=go lang"
	if got != want {
		t.Fatalf("cacheKey = %q, want %q", got, want)
	}
}

func TestCacheKeyAndTagsUseBlogTag(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/blogs?blog_tag=Go&tag=RSS&q=x&type=legacy", nil)
	want := "GET /api/v1/blogs?blog_tag=Go&q=x&tag=RSS"
	if got := cacheKey(r); got != want {
		t.Fatalf("cacheKey = %q, want %q", got, want)
	}
	tags := cacheTags(r)
	if !hasPrefix(tags, "blog_tag:Go") || !hasPrefix(tags, "tag:RSS") {
		t.Fatalf("cacheTags = %v, want blog_tag 与文章 tag", tags)
	}
}

func TestCacheKeyIncludesPage(t *testing.T) {
	// page 不进 key 的话，第 2 页起全部命中第 1 页的缓存响应——翻页看起来"坏掉"了。
	first := cacheKey(httptest.NewRequest(http.MethodGet, "/api/v1/blogs?limit=30", nil))
	second := cacheKey(httptest.NewRequest(http.MethodGet, "/api/v1/blogs?limit=30&page=2", nil))
	if first == second {
		t.Fatalf("page 没进缓存 key：两页共用 %q", first)
	}
	if want := "GET /api/v1/blogs?limit=30&page=2"; second != want {
		t.Fatalf("cacheKey = %q, want %q", second, want)
	}
}

func TestCacheMiddlewareCoalescesConcurrentMisses(t *testing.T) {
	cache := &fakeCacheCounting{store: map[string]entry{}}
	var calls int32
	stub := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		// 制造并发窗口：让其余请求都先在 flight 上等待，再返回。
		time.Sleep(100 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"items":[]}`))
	})
	s := &server{deps: Deps{Cache: cache}, flights: newFlightGroup()}
	ts := httptest.NewServer(s.cacheMiddleware(stub))
	defer ts.Close()

	const n = 20
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			resp, err := http.Get(ts.URL + "/api/v1/feed?limit=30")
			if err != nil {
				t.Errorf("get: %v", err)
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("status = %d, want 200", resp.StatusCode)
			}
		}()
	}
	wg.Wait()
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("并发未命中回源次数 = %d, want 1（应合并为一次）", got)
	}
	if cache.puts != 1 {
		t.Fatalf("puts = %d, want 1", cache.puts)
	}
}

func TestCacheMiddlewareFailureNotCoalescedIntoCache(t *testing.T) {
	cache := &fakeCacheCounting{store: map[string]entry{}}
	var calls int32
	stub := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		time.Sleep(50 * time.Millisecond)
		w.WriteHeader(http.StatusInternalServerError)
	})
	s := &server{deps: Deps{Cache: cache}, flights: newFlightGroup()}
	ts := httptest.NewServer(s.cacheMiddleware(stub))
	defer ts.Close()

	const n = 10
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			resp, err := http.Get(ts.URL + "/api/v1/feed?limit=30")
			if err != nil {
				t.Errorf("get: %v", err)
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500", resp.StatusCode)
			}
		}()
	}
	wg.Wait()
	if cache.puts != 0 {
		t.Fatalf("非 200 响应不应进缓存，puts = %d", cache.puts)
	}
	if got := atomic.LoadInt32(&calls); got < 2 {
		t.Fatalf("回源失败后等待者应各自重试，回源次数 = %d, want >= 2", got)
	}
}

func keysOf(c *fakeCacheCounting) []string {
	out := make([]string, 0, len(c.store))
	for k := range c.store {
		out = append(out, k)
	}
	return out
}

func hasPrefix(tags []string, prefix string) bool {
	for _, t := range tags {
		if len(t) >= len(prefix) && t[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}
