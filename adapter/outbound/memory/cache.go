package memory

import (
	"container/list"
	"log/slog"
	"sync"
	"time"
)

// Cache 是进程内的 API 响应缓存（F-12 / T-3.6）：有上限 LRU + 短 TTL +
// 按前缀失效（day: / tag: / path:）。双上限（条目数与总字节）防单条大响应
// 吃满内存（E-12-03 / E-12-08）；重启即空，无持久化、无迁移（F-12 §5）。
//
// 装配：只在 cmd/serve 组合根构造（crawl 进程不持有缓存实例，F-12 §2）；
// 跨进程失效由 serve 侧轮询 crawl_runs 水位后调用失效方法（F-12 §6：
// 不能写成「crawl 直接清 serve 的缓存」）。
//
// 并发安全；同一 key 并发未命中允许多个回源（v1 不做 singleflight，E-12-02）。
type Cache struct {
	mu         sync.Mutex
	entries    map[string]*list.Element
	order      *list.List // front = 最近使用；back = 待淘汰
	maxEntries int
	maxBytes   int64
	ttl        time.Duration
	now        func() time.Time // 可注入假时钟（测试）
	totalBytes int64
}

type cacheEntry struct {
	key     string
	body    []byte
	tags    []string
	expires time.Time
}

// NewCache 构造。maxEntries / maxBytes / ttl 取 X-05 §1.2 配置键
// （API_CACHE_MAX_ENTRIES / API_CACHE_MAX_BYTES / API_CACHE_TTL）。
func NewCache(maxEntries int, maxBytes int64, ttl time.Duration) *Cache {
	if maxEntries <= 0 {
		maxEntries = 2000
	}
	if maxBytes <= 0 {
		maxBytes = 32 << 20 // 32MB
	}
	if ttl <= 0 {
		ttl = 45 * time.Second
	}
	return &Cache{
		entries:    make(map[string]*list.Element, maxEntries/4+1),
		order:      list.New(),
		maxEntries: maxEntries,
		maxBytes:   maxBytes,
		ttl:        ttl,
		now:        time.Now,
	}
}

// Get 返回命中的响应体（TTL 内且被使用过的条目刷新 LRU 位置）。
// 过期条目就地删除并视为未命中（B-12-03）。
func (c *Cache) Get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	e := el.Value.(*cacheEntry)
	if c.now().After(e.expires) {
		c.removeLocked(el)
		// F-12 §9：expired 是四态日志之一；用 debug 避免 TTL 过期成为常态噪音。
		slog.Debug("api_cache_expired", "cache", "expired", "key", key)
		return nil, false
	}
	c.order.MoveToFront(el)
	return e.body, true
}

// Put 写入缓存并登记失效标签（F-12 §4：day:YYYY-MM-DD 与 tag:<原样 tag>）。
// 单条超过总字节上限的三分之一直接不缓存（E-12-08）；超过双上限时
// 从 LRU 尾部淘汰（B-12-05）。
func (c *Cache) Put(key string, body []byte, tags []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if int64(len(body)) > c.maxBytes/3 {
		return // 单条过大，不缓存（防 OOM）
	}
	if el, ok := c.entries[key]; ok {
		c.removeLocked(el) // 覆盖写：先移除旧条目再插入
	}
	if len(c.entries) >= c.maxEntries {
		c.evictLocked(c.maxEntries - len(c.entries) + 1)
	}
	for c.totalBytes+int64(len(body)) > c.maxBytes && c.order.Len() > 0 {
		c.evictLocked(1)
	}
	e := &cacheEntry{key: key, body: body, tags: tags, expires: c.now().Add(c.ttl)}
	c.entries[key] = c.order.PushFront(e)
	c.totalBytes += int64(len(body))
}

// InvalidateByPrefix 失效所有标签带指定前缀的条目（如 "day:2026-11-14"、"tag:go"）。
func (c *Cache) InvalidateByPrefix(prefix string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for el := c.order.Back(); el != nil; {
		prev := el.Prev()
		e := el.Value.(*cacheEntry)
		for _, tag := range e.tags {
			if len(tag) >= len(prefix) && tag[:len(prefix)] == prefix {
				c.removeLocked(el)
				n++
				break
			}
		}
		el = prev
	}
	return n
}

// InvalidateByDay 失效指定日期的条目（F-12 §6 接口形态）。
func (c *Cache) InvalidateByDay(day string) int { return c.InvalidateByPrefix("day:" + day) }

// InvalidateByTag 失效指定 tag 的条目（原样精确，F-2.5）。
func (c *Cache) InvalidateByTag(tag string) int { return c.InvalidateByPrefix("tag:" + tag) }

// InvalidateAll 清空缓存。v1 的 crawl_runs 不记录每轮新增文章的 day/tag
// 清单，serve 侧发现新完成轮次时保守全失效（TTL 兜底；UC-12-03 不依赖
// TTL 自然过期）；前缀粒度接口保留，供 F-09 后续细化到按天/tag 精确失效。
func (c *Cache) InvalidateAll() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(c.entries)
	c.entries = make(map[string]*list.Element, c.maxEntries/4+1)
	c.order.Init()
	c.totalBytes = 0
	return n
}

// Len 返回当前条目数（观测 / 测试用）。
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func (c *Cache) removeLocked(el *list.Element) {
	e := c.order.Remove(el).(*cacheEntry)
	delete(c.entries, e.key)
	c.totalBytes -= int64(len(e.body))
}

// evictLocked 从 LRU 尾部淘汰 n 个条目。
func (c *Cache) evictLocked(n int) {
	for i := 0; i < n; i++ {
		el := c.order.Back()
		if el == nil {
			return
		}
		c.removeLocked(el)
	}
}
