package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/core/usecase/claim"
	"blogroam/core/usecase/directory"
	"blogroam/core/usecase/emailapply"
	"blogroam/core/usecase/feed"
	"blogroam/core/usecase/feedback"
	"blogroam/core/usecase/identity"
	"blogroam/core/usecase/search"
	"blogroam/core/usecase/submission"
	"blogroam/platform/log"
)

// handlers.go 实现 T-3.1 / T-3.3 / T-3.4 的读端点（B）。
// 契约形状以 X-01 v1.0 与 testdata/api/v1/*.json 冻结样例为准：
//   - 列表包络 {items, next_cursor}；/feed 附加 day_groups、/search 附加
//     total_capped（X-01 §1.1）；空列表 items=[]、next_cursor=null，不 404；
//   - 卡片投影（F-01 §4）字段：id / title / blog_id / blog_name / author /
//     published_at / url / tags / summary / day_group；
//   - 时间统一 ISO 8601 + 北京时间偏移（X-02 §1.2，转换只在输出层）；
//   - cursor 不透明（port.EncodeCursor）；失效回落第一页（E-01-02）；
//   - limit 非数字 / 超上限收敛（E-01-03），不报 5xx。

// cst 是展示时区（北京时间），口径单点定义在 platform/log.Beijing
// （X-02 §1.2），与日志 ts 同源，不在本包再写一份 FixedZone。
var cst = log.Beijing()

// Deps 注入读路径用例（A 在 New() 预留的扩展点）。
type Deps struct {
	Feed      *feed.UseCase
	Search    *search.UseCase
	Directory *directory.UseCase
	Options   Options
	// Cache 是 API 响应缓存（F-12 / T-3.6；adapter/outbound/memory.Cache
	// 结构性满足 ResponseCache）。nil = 不启用（单测 / crawl 场景）。
	Cache ResponseCache
	// Identity 是邮箱一次性令牌用例（v0.3）；nil = 骨架未装配，
	// 写端点返回 503 装配错误，New(Deps{}) 的公开读不受影响。
	Identity *identity.UseCase
	// Security 是 X-01 §3 四档限流与 X-04 S-04 同源校验的装配开关；
	// 零值（Enabled=false）不注册中间件，骨架 / 单测保持原行为。
	Security SecurityConfig

	// ---- T-4.x / T-5.1 新增（全部可选；nil = 对应端点不注册，骨架保持
	// 501 + taskHints，既有 server_test.go / auth_test.go 口径不变）----
	Claims      *claim.UseCase         // F-05 认领用例
	Submissions *submission.UseCase    // F-06 入驻用例
	Health      HealthOps              // F-07 feed 自改 / 重试 / 下架（*health.UseCase 满足）
	Admin       AdminStore             // F-08 统计 / 源列表 / 改资料（*sqlite.Repository 满足）
	FeedCheck   submission.FeedChecker // F-06/F-08 自动检查（组合根与入驻用例共用同一实例）
	Clock       port.Clock             // 输出时间戳 / AddSource now；nil 回落 time.Now

	// Feedback 是问题反馈用例（F-15）；nil = 未装配，/api/v1/feedback 仍走
	// 501 + taskHints 占位，骨架 New(Deps{}) 口径不变。
	Feedback *feedback.UseCase
	// EmailApply 是邮件提交博客入驻用例；nil = 未装配，
	// /api/v1/email-apply 仍走 501 + taskHints 占位。
	EmailApply *emailapply.UseCase
}

// Options 是入口层的分页与长度约束（X-01 §3；组合根从 config 装配）。
type Options struct {
	DefaultLimit int // 默认 30（PAGE_SIZE）
	MaxLimit     int // 上限 100（MAX_PAGE_SIZE）
	MinQueryLen  int // 搜索关键词最短长度 2
	MaxQueryLen  int // 搜索关键词最大长度 50
}

// DefaultOptions 与 X-01 §3 一致；组合根可用 config 覆盖。
func DefaultOptions() Options {
	return Options{DefaultLimit: 30, MaxLimit: 100, MinQueryLen: 2, MaxQueryLen: 50}
}

type server struct {
	deps Deps
	// flights 合并同一 cache key 的并发未命中（F-12 v0.2）。nil 时退化为
	// 每个请求各自回源，与 v0.1 行为一致（New 总会初始化）。
	flights *flightGroup
}

// ---- 卡片投影 ----

type cardJSON struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	BlogID      string   `json:"blog_id"`
	BlogNo      *int64   `json:"blog_no"`
	BlogName    string   `json:"blog_name"`
	BlogIconURL *string  `json:"blog_icon_url"`
	Author      *string  `json:"author"`
	PublishedAt string   `json:"published_at"`
	URL         string   `json:"url"`
	Tags        []string `json:"tags"`
	Summary     *string  `json:"summary"`
	DayGroup    string   `json:"day_group"`
}

func (s *server) cards(articles []*model.Article, names, icons map[model.BlogID]string, nos map[model.BlogID]int64) []cardJSON {
	out := make([]cardJSON, 0, len(articles))
	for _, a := range articles {
		c := cardJSON{
			ID:          a.ID.String(),
			Title:       a.Title,
			BlogID:      a.BlogID.String(),
			BlogName:    names[a.BlogID],
			PublishedAt: time.Unix(a.PublishedAt, 0).In(cst).Format(time.RFC3339),
			URL:         a.URL, // 源原样值，不追加追踪参数（E-10-12）
			Tags:        tagsJSON(a.Tags),
			DayGroup:    time.Unix(a.PublishedAt, 0).In(cst).Format("2006-01-02"),
		}
		if no := nos[a.BlogID]; no > 0 {
			c.BlogNo = &no
		}
		if icon := icons[a.BlogID]; icon != "" {
			c.BlogIconURL = &icon
		}
		if a.Author != "" {
			c.Author = &a.Author
		}
		if a.Summary != "" {
			c.Summary = &a.Summary
		}
		out = append(out, c)
	}
	return out
}

func tagsJSON(tags []model.Tag) []string {
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		out = append(out, string(t))
	}
	return out
}

func blogIDs(articles []*model.Article) []model.BlogID {
	seen := make(map[model.BlogID]struct{}, len(articles))
	ids := make([]model.BlogID, 0, len(articles))
	for _, a := range articles {
		if _, ok := seen[a.BlogID]; !ok {
			seen[a.BlogID] = struct{}{}
			ids = append(ids, a.BlogID)
		}
	}
	return ids
}

// nextCursor：页满才有下一页（复合键 (published_at, id)，X-01 §1）。
func nextCursor(articles []*model.Article, limit int) *string {
	if len(articles) == 0 || len(articles) < limit {
		return nil
	}
	last := articles[len(articles)-1]
	c := port.EncodeCursor(last.PublishedAt, last.ID.String())
	return &c
}

// parseLimit 收敛 limit（E-01-03：非数字 / 超上限不报 5xx）。
func (s *server) parseLimit(raw string) int {
	if raw == "" {
		return s.deps.Options.DefaultLimit
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return s.deps.Options.DefaultLimit
	}
	if n > s.deps.Options.MaxLimit {
		return s.deps.Options.MaxLimit
	}
	return n
}

// parsePage 收敛页码（E-03-04：非数字 / 小于 1 回落第一页，不报 4xx）。
// 上界不在这里判——要等匹配条数出来才知道最后一页是哪页。
func parsePage(raw string) int {
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 1
	}
	return n
}

// ---- GET /api/v1/feed（T-3.1 / F-01）----

func (s *server) handleFeed(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	fq := port.FeedQuery{
		Cursor: q.Get("cursor"),
		Tag:    strings.TrimSpace(q.Get("tag")),
		Limit:  s.parseLimit(q.Get("limit")),
	}
	articles, err := s.deps.Feed.List(r.Context(), fq)
	if err != nil {
		s.queryFailed(w, r, "E-01-07", err)
		return
	}
	names, err := s.deps.Directory.NamesOf(r.Context(), blogIDs(articles))
	if err != nil {
		s.queryFailed(w, r, "E-01-07", err)
		return
	}
	icons, err := s.deps.Directory.IconsOf(r.Context(), blogIDs(articles))
	if err != nil {
		s.queryFailed(w, r, "E-01-07", err)
		return
	}
	nos, err := s.deps.Directory.NosOf(r.Context(), blogIDs(articles))
	if err != nil {
		s.queryFailed(w, r, "E-01-07", err)
		return
	}
	cards := s.cards(articles, names, icons, nos)

	// day_groups：本页覆盖的日期（倒序去重；F-01 §6 冻结形状）。
	days := make([]string, 0, len(cards))
	seen := make(map[string]bool, len(cards))
	for _, c := range cards {
		if !seen[c.DayGroup] {
			seen[c.DayGroup] = true
			days = append(days, c.DayGroup)
		}
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"items":       cards,
		"next_cursor": nextCursor(articles, fq.Limit),
		"day_groups":  days,
	})
}

// ---- GET /api/v1/search（T-3.3 / F-02）----

func (s *server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kw := strings.TrimSpace(q.Get("q"))
	if rl := len([]rune(kw)); rl > 0 && rl < s.deps.Options.MinQueryLen {
		// X-01 §3：空 q 视为未指定；短于最短长度拒绝（E-02-02）。
		writeError(w, r, http.StatusBadRequest, "E-02-02",
			msgQueryTooShort, nil)
		return
	} else if rl > s.deps.Options.MaxQueryLen {
		kw = string([]rune(kw)[:s.deps.Options.MaxQueryLen]) // 超长截断（E-02-02）
	}
	sq := port.SearchQuery{
		Q:      kw,
		Tag:    strings.TrimSpace(q.Get("tag")),
		Cursor: q.Get("cursor"),
		Limit:  s.parseLimit(q.Get("limit")),
	}
	res, err := s.deps.Search.Search(r.Context(), sq)
	if err != nil {
		s.queryFailed(w, r, "E-02-07", err)
		return
	}
	names, err := s.deps.Directory.NamesOf(r.Context(), blogIDs(res.Articles))
	if err != nil {
		s.queryFailed(w, r, "E-02-07", err)
		return
	}
	icons, err := s.deps.Directory.IconsOf(r.Context(), blogIDs(res.Articles))
	if err != nil {
		s.queryFailed(w, r, "E-02-07", err)
		return
	}
	nos, err := s.deps.Directory.NosOf(r.Context(), blogIDs(res.Articles))
	if err != nil {
		s.queryFailed(w, r, "E-02-07", err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"items":        s.cards(res.Articles, names, icons, nos),
		"next_cursor":  nextCursor(res.Articles, sq.Limit),
		"total_capped": res.Capped,
	})
}

// ---- GET /api/v1/blogs（T-3.4 / F-03）----

type blogJSON struct {
	ID            string   `json:"id"`
	No            *int64   `json:"no"`
	Name          string   `json:"name"`
	SiteURL       string   `json:"site_url"`
	IconURL       *string  `json:"icon_url"`
	Status        string   `json:"status"`
	LastSuccessAt *string  `json:"last_success_at"`
	Description   *string  `json:"description"`
	Claimed       bool     `json:"claimed"`
	Origin        string   `json:"origin"`    // 收录来源（迁移 0012）：curated / submitted；只读，写接口不接受
	Tags          []string `json:"tags"`      // 文章派生 tag（F-03 §4，查询时聚合，不落库）
	BlogTags      []string `json:"blog_tags"` // 博客自填标签（迁移 0016，与 tags 不同源）
}

func blogToJSON(c *directory.BlogCard) blogJSON {
	b := blogJSON{
		ID:       c.Blog.ID.String(),
		Name:     c.Blog.Name,
		SiteURL:  c.Blog.SiteURL,
		Status:   string(c.Blog.Status),
		Claimed:  c.Claimed,
		Origin:   string(c.Blog.Origin),
		Tags:     tagsJSON(c.Tags),
		BlogTags: submission.BlogTagsOf(c.Blog.BlogTags),
	}
	// 零值兜底：只有未迁移库或测试里手工构造的 Blog 才会是空串，
	// 按系统订阅呈现，避免前端拿到非法枚举值。
	if b.Origin == "" {
		b.Origin = string(model.BlogOriginCurated)
	}
	if c.Blog.No > 0 {
		no := c.Blog.No
		b.No = &no
	}
	if c.Blog.LastSuccessAt != 0 {
		t := time.Unix(c.Blog.LastSuccessAt, 0).In(cst).Format(time.RFC3339)
		b.LastSuccessAt = &t
	}
	if c.Blog.Description != "" {
		b.Description = &c.Blog.Description
	}
	if c.Blog.IconURL != "" {
		b.IconURL = &c.Blog.IconURL
	}
	return b
}

func (s *server) handleBlogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kw := strings.TrimSpace(q.Get("q"))
	// 成员搜索只做超长截断，不设最短长度（单个汉字也可能是有意义的名字）；
	// 与 /search 的关键词口径各自独立。
	if rl := len([]rune(kw)); rl > s.deps.Options.MaxQueryLen {
		kw = string([]rune(kw)[:s.deps.Options.MaxQueryLen])
	}
	lq := directory.ListQuery{
		Page:    parsePage(q.Get("page")),
		Limit:   s.parseLimit(q.Get("limit")),
		Tag:     strings.TrimSpace(q.Get("tag")),
		BlogTag: strings.TrimSpace(q.Get("blog_tag")),
		Q:       kw,
	}
	total, err := s.deps.Directory.Total(r.Context())
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	// 分页器要的是「当前筛选下有多少条」；无筛选时它恒等于收录总数，不必多跑一条 COUNT。
	matched := total
	if lq.Filtered() {
		if matched, err = s.deps.Directory.Matched(r.Context(), lq); err != nil {
			s.queryFailed(w, r, "E-90-02", err)
			return
		}
	}
	// 越界页收敛到最后一页：分享出去的 ?page=N 在目录缩小后也不该是一页空白。
	pages := (matched + lq.Limit - 1) / lq.Limit
	if pages < 1 {
		pages = 1
	}
	if lq.Page > pages {
		lq.Page = pages
	}
	cards, err := s.deps.Directory.List(r.Context(), lq)
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	items := make([]blogJSON, 0, len(cards))
	for _, c := range cards {
		items = append(items, blogToJSON(c))
	}
	// /blogs 按页码翻页后不再产出游标：next_cursor 恒为 null，
	// 只为守住 X-01 §1.1 的通用列表包络（同 /blocks 的处理）。
	writeJSON(w, r, http.StatusOK, map[string]any{
		"items":       items,
		"next_cursor": nil,
		"page":        lq.Page,
		"total":       total,
		"matched":     matched,
	})
}

// ---- GET /api/v1/blogs/{id}（T-3.4 / F-03）----

// blogCardByParam 解析路径参数：纯数字按公开编号（类 QQ 号，/blogs/1001）查，
// 其余按内部 id 查，兼容旧的 ULID 链接。
func (s *server) blogCardByParam(r *http.Request, raw string) (*directory.BlogCard, error) {
	if no, err := strconv.ParseInt(raw, 10, 64); err == nil && no > 0 {
		return s.deps.Directory.GetByNo(r.Context(), no)
	}
	return s.deps.Directory.Get(r.Context(), model.BlogID(raw))
}

func (s *server) handleBlogDetail(w http.ResponseWriter, r *http.Request) {
	card, err := s.blogCardByParam(r, chi.URLParam(r, "id"))
	if errors.Is(err, directory.ErrNotFound) {
		writeError(w, r, http.StatusNotFound, "E-03-01", msgBlogNotFound, nil)
		return
	}
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"blog":    blogToJSON(card),
		"claimed": card.Claimed,
		"tags":    tagsJSON(card.Tags),
	})
}

// ---- GET /api/v1/blogs/{id}/articles（T-3.4 / F-03，卡片投影复用 F-01）----

func (s *server) handleBlogArticles(w http.ResponseWriter, r *http.Request) {
	// 先确认博客存在（E-03-01 → 404）；offline 博客文章列表为空（E-03-02）。
	card, err := s.blogCardByParam(r, chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, directory.ErrNotFound) {
			writeError(w, r, http.StatusNotFound, "E-03-01", msgBlogNotFound, nil)
			return
		}
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	id := card.Blog.ID
	q := r.URL.Query()
	lq := directory.ListQuery{
		Cursor: q.Get("cursor"),
		Limit:  s.parseLimit(q.Get("limit")),
	}
	articles, err := s.deps.Directory.Articles(r.Context(), id, lq)
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	names := map[model.BlogID]string{id: card.Blog.Name}
	icons := map[model.BlogID]string{}
	if card.Blog.IconURL != "" {
		icons[id] = card.Blog.IconURL
	}
	nos := map[model.BlogID]int64{}
	if card.Blog.No > 0 {
		nos[id] = card.Blog.No
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"items":       s.cards(articles, names, icons, nos),
		"next_cursor": nextCursor(articles, lq.Limit),
	})
}

// queryFailed 统一记录并返回 5xx（X-03 §1：服务端或依赖失败）。
func (s *server) queryFailed(w http.ResponseWriter, r *http.Request, code string, err error) {
	logger().Error("http_query_failed",
		"request_id", requestIDOf(r),
		"method", r.Method,
		"path", r.URL.Path,
		"error_code", code,
		"error", err.Error(),
	)
	writeError(w, r, http.StatusInternalServerError, code, msgInternalError, nil)
}
