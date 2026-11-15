package httpapi

import (
	"net/http"
	"strings"
	"time"
)

// ResponseCache 是入口层对 API 响应缓存的窄视图（F-12 §6）。
// adapter/outbound/memory.Cache 结构性满足；本包不 import 任何 outbound
// 包（结构 §5），具体实现由 cmd/serve 组合根注入；nil = 不启用。
type ResponseCache interface {
	Get(key string) ([]byte, bool)
	Put(key string, body []byte, tags []string)
}

// cacheablePaths 是可缓存的公开读端点白名单（F-12 §2 / E-12-06：
// 白名单制——/auth/*、/admin/*、/notifications* 等用户态响应一律不缓存）。
var cacheablePrefixes = []string{"/api/v1/feed", "/api/v1/search", "/api/v1/blogs"}

// uncacheablePrefixes 是用户态端点的显式黑名单：即使将来有人把可缓存
// 前缀放宽到 /api/v1，也必须先在这里保持不放行。F-13 的关注列表 / 更新流 /
// 关注状态、F-14 的隐藏清单都带当前用户身份，缓存会造成串号（E-12-06；
// UC-14-09 专门验证 u1 不会看到 u2 的清单）。/api/v1/feed 仍留在白名单。
var uncacheablePrefixes = []string{"/api/v1/following", "/api/v1/blocks"}

func cacheable(path string) bool {
	for _, p := range uncacheablePrefixes {
		if path == p || strings.HasPrefix(path, p+"/") {
			return false
		}
	}
	for _, p := range cacheablePrefixes {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

// cacheMiddleware 对白名单 GET 做响应缓存：命中直接回放（不查库，UC-12-01）；
// 未命中回源并缓存 200 响应（B-12-01/02）。非白名单请求零开销透传。
func (s *server) cacheMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.deps.Cache == nil || r.Method != http.MethodGet || !cacheable(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		// 白名单端点目前都是无状态公开读，但显式声明 Vary，避免任何中间缓存
		// 把带会话 cookie 的响应发给别的用户。若将来有人往白名单里加用户态
		// 字段，必须同步调整 cacheKey 与本中间件的位置，否则会串号。
		w.Header().Set("Vary", "Cookie")
		key := cacheKey(r)
		if body, ok := s.deps.Cache.Get(key); ok {
			logger().Info("http_cache_hit", "request_id", requestIDOf(r),
				"method", r.Method, "path", r.URL.Path, "cache", "hit")
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("X-Cache", "hit")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
			return
		}
		// F-12 §9：X-03 基础日志要求 cache=hit|miss|expired|invalidated 四态。
		// expired 由 memory.Cache 在过期淘汰时就地记录；invalidated 由
		// cmd/serve 的 crawl_runs 轮询记录；此处记 miss 并给出响应头便于联调。
		logger().Info("http_cache_miss", "request_id", requestIDOf(r),
			"method", r.Method, "path", r.URL.Path, "cache", "miss")
		w.Header().Set("X-Cache", "miss")
		rec := &cacheRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if rec.status == http.StatusOK && len(rec.body) > 0 {
			s.deps.Cache.Put(key, rec.body, cacheTags(r))
		}
	})
}

// cacheKey 归一请求 key（F-12 §4：method + path + 归一后的 query；
// 参数排序、空白 trim、忽略无关参数；不含 cookie 与用户标识）。
func cacheKey(r *http.Request) string {
	q := r.URL.Query()
	parts := make([]string, 0, 5)
	for _, name := range []string{"blog_tag", "cursor", "limit", "q", "tag"} { // 字典序 = 排序
		if v := strings.TrimSpace(q.Get(name)); v != "" {
			parts = append(parts, name+"="+v)
		}
	}
	return r.Method + " " + r.URL.Path + "?" + strings.Join(parts, "&")
}

// cacheTags 登记失效标签：path:<类> + day:<今天> + tag:<原样文章 tag>（如有）
// + blog_tag:<博客自填标签>（如有，迁移 0016）。
func cacheTags(r *http.Request) []string {
	class := "blogs"
	switch {
	case r.URL.Path == "/api/v1/feed":
		class = "feed"
	case r.URL.Path == "/api/v1/search":
		class = "search"
	}
	tags := []string{"path:" + class, "day:" + time.Now().In(cst).Format("2006-01-02")}
	if tag := strings.TrimSpace(r.URL.Query().Get("tag")); tag != "" {
		tags = append(tags, "tag:"+tag)
	}
	if blogTag := strings.TrimSpace(r.URL.Query().Get("blog_tag")); blogTag != "" {
		tags = append(tags, "blog_tag:"+blogTag)
	}
	return tags
}

// cacheRecorder 捕获回源响应（body + 状态码）用于缓存写入。
type cacheRecorder struct {
	http.ResponseWriter
	status int
	body   []byte
}

func (r *cacheRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *cacheRecorder) Write(b []byte) (int, error) {
	r.body = append(r.body, b...)
	return r.ResponseWriter.Write(b)
}
