package httpapi

// admin.go 实现 F-08 / T-5.1 的管理端端点与 F-03/F-07 的博主改资料 / feed 自改，
// 以及被各 handler 共用的窄端口与鉴权 / 输出辅助。
//
// 装配约定（保持既有骨架契约，不改任何既有测试口径）：
//   - 新端点只在对应 Deps 字段注入时注册（见 server.go）；New(Deps{}) 仍走
//     /api/v1/* 占位返回 501 + taskHints，server_test.go / auth_test.go 不变。
//   - httpapi 只依赖 core/* 里定义的窄接口，绝不 import adapter/outbound/sqlite，
//     具体实现由 cmd/serve 组合根注入（结构 §5 依赖方向）。
//   - 所有 /admin/* 在服务端校验 role=admin（X-04），不靠前端隐藏按钮。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/core/usecase/claim"
	"blogroam/core/usecase/health"
	"blogroam/core/usecase/notify"
	"blogroam/core/usecase/submission"
	"blogroam/platform/idgen"
)

// ---- 组合根注入的窄端口（httpapi 不依赖具体适配器）----

// AdminStore 是管理端 / 改资料对持久化的窄视图（*sqlite.Repository 结构性满足）。
type AdminStore interface {
	Stats(ctx context.Context) (sources, articles, abnormal, claims int64, err error)
	ListSourcesPaged(ctx context.Context, status, cursor string, limit int) ([]*model.Source, error)
	AddSource(ctx context.Context, id, name, siteURL, feedURL, description, blogTags string, now int64) error
	PatchSource(ctx context.Context, id string, patch map[string]any, now int64) (bool, error)
	SourceByID(ctx context.Context, id model.SourceID) (*model.Source, bool, error)
	OwnerOf(ctx context.Context, id model.SourceID) (string, bool, error)
	IDByFeedURL(ctx context.Context, feedURL string) (string, bool, error)

	// 文章审核（迁移 0019）：全局开关 + 待审列表 + 批量通过。
	ArticleReviewEnabled(ctx context.Context) (bool, error)
	SetArticleReviewEnabled(ctx context.Context, enabled bool, now int64) error
	ListPendingArticles(ctx context.Context, cursor string, limit int) ([]*model.Article, error)
	ApproveArticles(ctx context.Context, ids []model.ArticleID) (int64, error)
	NamesOf(ctx context.Context, ids []model.BlogID) (map[model.BlogID]string, error)
}

// HealthOps 是 health.UseCase 对入口层的窄视图（*health.UseCase 结构性满足）。
// feed 自改 / 重试 / 下架复用同一状态机，不在 handler 里重写验证逻辑。
type HealthOps interface {
	ChangeFeed(ctx context.Context, id model.SourceID, newFeedURL, discoveredFrom string) (model.BlogStatus, error)
	Retry(ctx context.Context, id model.SourceID) (model.BlogStatus, error)
	Offline(ctx context.Context, id model.SourceID) error
}

// Notifications 是 notify.UseCase 对入口层的窄视图（*notify.UseCase 结构性满足）。
type Notifications interface {
	List(ctx context.Context, userID model.UserID, limit int) ([]notify.Notification, int, error)
	MarkRead(ctx context.Context, userID model.UserID, id string) (bool, error)
}

// ---- 共用辅助 ----

// requireLogin：所有写端点从 PrincipalFrom 取身份；未登录 401 E-04-10。
func (s *server) requireLogin(w http.ResponseWriter, r *http.Request) (*model.Principal, bool) {
	p, ok := PrincipalFrom(r.Context())
	if !ok {
		writeError(w, r, http.StatusUnauthorized, "E-04-10", msgLoginRequired, nil)
		return nil, false
	}
	return p, true
}

// requireAdmin：管理端一律先登录、再同时校验 role=admin 与「从后台入口
// 签发的会话」（scope=console），否则 403 E-08-01。
// 2026-11-15 入口隔离：管理员账号在前台登录会被签发层拒绝；即便存在历史
// reader 会话，也拿不到任何 /api/v1/admin/* 数据。展示层门控不是权限边界，
// 这里才是。
func (s *server) requireAdmin(w http.ResponseWriter, r *http.Request) (*model.Principal, bool) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return nil, false
	}
	if p.Role != model.RoleAdmin || p.Scope != model.ScopeConsole {
		writeError(w, r, http.StatusForbidden, "E-08-01", msgForbidden, nil)
		return nil, false
	}
	return p, true
}

// ownedBlog 校验「认领人本人 / 管理员」；返回 false 时已写好错误体。
// 未认领或不存在 → 404 / 403，越权统一 403（E-07-01 / E-03-01）。
func (s *server) ownedBlog(w http.ResponseWriter, r *http.Request, p *model.Principal, id string) bool {
	if s.deps.Admin == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("admin store 未装配"))
		return false
	}
	_, found, err := s.deps.Admin.SourceByID(r.Context(), model.SourceID(id))
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return false
	}
	if !found {
		writeError(w, r, http.StatusNotFound, "E-03-01", msgBlogNotFound, nil)
		return false
	}
	owner, claimed, err := s.deps.Admin.OwnerOf(r.Context(), model.SourceID(id))
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return false
	}
	// 授权口径集中在 claim.CanOperateBlog（port/claim.go「判定不散落在
	// handler」），handler 只保留查库与错误映射。
	if !claim.CanOperateBlog(claimed, owner, p) {
		writeError(w, r, http.StatusForbidden, "E-07-01", msgNoBlogAccess, nil)
		return false
	}
	return true
}

func (s *server) nowUnix() int64 {
	if s.deps.Clock != nil {
		return s.deps.Clock.Now().Unix()
	}
	return time.Now().Unix()
}

// iso 把 unix 秒转 ISO 8601 + 北京时间偏移（X-02 §1.2，转换只在输出层）。
func iso(ts int64) string {
	if ts == 0 {
		return ""
	}
	return time.Unix(ts, 0).In(cst).Format(time.RFC3339)
}

// decodeBody 解析 JSON 请求体；非法 / 空体返回零值结构（由字段校验兜底）。
func decodeBody(r *http.Request, dst any) {
	_ = json.NewDecoder(r.Body).Decode(dst)
}

// pageNext 依「页满才有下一页」生成复合 cursor（与 sqlite 各 Store 对齐）。
func pageNext(n, limit int, at int64, id string) *string {
	if n == 0 || n < limit || limit <= 0 {
		return nil
	}
	c := port.EncodeCursor(at, id)
	return &c
}

// ---- 响应投影（形状与 admin.ts / X-01 §1.1 冻结字段一致）----

type submissionJSON struct {
	ID              string          `json:"id"`
	BlogName        string          `json:"blog_name"`
	SiteURL         string          `json:"site_url"`
	FeedURL         string          `json:"feed_url"`
	IconURL         string          `json:"icon_url"`
	BlogTags        []string        `json:"blog_tags"`
	Status          string          `json:"status"`
	AutoCheckResult json.RawMessage `json:"auto_check_result,omitempty"`
	RejectReason    string          `json:"reject_reason,omitempty"`
	CreatedAt       string          `json:"created_at"`
	// 归属验证（F-06 v0.5）：方式与时间是审核判据，对管理员始终可见。
	OwnershipMethod     string `json:"ownership_method,omitempty"`
	OwnershipVerifiedAt string `json:"ownership_verified_at,omitempty"`
	// Challenge 是一次性归属凭证，**仅本人可见**（C-10 / X-04 S-02），
	// 管理员队列与审核详情不下发；reveal 由调用方按访问者身份决定。
	Challenge string `json:"challenge,omitempty"`
}

func submissionToJSON(x *submission.Submission, reveal bool) submissionJSON {
	j := submissionJSON{
		ID: x.ID, BlogName: x.BlogName, SiteURL: x.SiteURL, FeedURL: x.FeedURL, IconURL: x.IconURL,
		BlogTags: submission.BlogTagsOf(x.BlogTags),
		Status:   string(x.Status), RejectReason: x.RejectReason, CreatedAt: iso(x.CreatedAt),
		OwnershipMethod: x.ChallengeMethod,
	}
	if x.OwnershipVerifiedAt > 0 {
		j.OwnershipVerifiedAt = iso(x.OwnershipVerifiedAt)
	}
	if reveal {
		j.Challenge = x.Challenge
	}
	if x.AutoCheckResult != "" {
		j.AutoCheckResult = json.RawMessage(x.AutoCheckResult)
	}
	return j
}

type claimJSON struct {
	ID        string `json:"id"`
	BlogID    string `json:"blog_id"`
	UserID    string `json:"user_id"`
	Method    string `json:"method"`
	Status    string `json:"status"`
	Challenge string `json:"challenge"`
	CreatedAt string `json:"created_at"`
}

func claimToJSON(c *claim.Claim) claimJSON {
	return claimJSON{
		ID: c.ID, BlogID: c.BlogID, UserID: c.UserID, Method: string(c.Method),
		Status: string(c.Status), Challenge: c.Challenge, CreatedAt: iso(c.CreatedAt),
	}
}

type sourceJSON struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	SiteURL             string `json:"site_url"`
	FeedURL             string `json:"feed_url"`
	Status              string `json:"status"`
	ConsecutiveFailures int    `json:"consecutive_failures"`
	LastFailureReason   string `json:"last_failure_reason"`
	LastCheckedAt       string `json:"last_checked_at"`
}

func sourceToJSON(x *model.Source) sourceJSON {
	return sourceJSON{
		ID: x.ID.String(), Name: x.Name, SiteURL: x.SiteURL, FeedURL: x.FeedURL,
		Status: string(x.Status), ConsecutiveFailures: x.ConsecutiveFailures,
		LastFailureReason: x.LastFailureReason, LastCheckedAt: iso(x.LastCheckedAt),
	}
}

// ---- GET /api/v1/admin/stats（F-08 §4 四项口径）----

func (s *server) handleAdminStats(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.deps.Admin == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("admin store 未装配"))
		return
	}
	sources, articles, abnormal, claims, err := s.deps.Admin.Stats(r.Context())
	if err != nil {
		s.queryFailed(w, r, "E-08-06", err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"sources": sources, "articles": articles, "abnormal": abnormal, "claims": claims,
	})
}

// ---- GET /api/v1/admin/queues?type=submission|claim&cursor=&limit=（F-08 §6）----

func (s *server) handleAdminQueues(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	q := r.URL.Query()
	limit := s.parseLimit(q.Get("limit"))
	cursor := q.Get("cursor")
	switch q.Get("type") {
	case "claim":
		if s.deps.Claims == nil {
			s.queryFailed(w, r, "E-90-02", errors.New("claim useCase 未装配"))
			return
		}
		items, err := s.deps.Claims.ListQueue(r.Context(), cursor, limit)
		if err != nil {
			s.queryFailed(w, r, "E-08-01", err)
			return
		}
		out := make([]claimJSON, 0, len(items))
		for _, c := range items {
			out = append(out, claimToJSON(c))
		}
		var next *string
		if len(items) > 0 {
			next = pageNext(len(items), limit, items[len(items)-1].CreatedAt, items[len(items)-1].ID)
		}
		writeJSON(w, r, http.StatusOK, map[string]any{"items": out, "next_cursor": next})
	default: // 缺省 / type=submission
		if s.deps.Submissions == nil {
			s.queryFailed(w, r, "E-90-02", errors.New("submission useCase 未装配"))
			return
		}
		items, err := s.deps.Submissions.ListQueue(r.Context(), cursor, limit)
		if err != nil {
			s.queryFailed(w, r, "E-08-01", err)
			return
		}
		out := make([]submissionJSON, 0, len(items))
		for _, x := range items {
			out = append(out, submissionToJSON(x, false)) // 管理员不下发归属凭证
		}
		var next *string
		if len(items) > 0 {
			next = pageNext(len(items), limit, items[len(items)-1].CreatedAt, items[len(items)-1].ID)
		}
		writeJSON(w, r, http.StatusOK, map[string]any{"items": out, "next_cursor": next})
	}
}

// ---- GET /api/v1/admin/sources?status=&cursor=&limit=（F-07 §6 / F-08 §6）----

func (s *server) handleAdminListSources(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.deps.Admin == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("admin store 未装配"))
		return
	}
	q := r.URL.Query()
	limit := s.parseLimit(q.Get("limit"))
	status := strings.TrimSpace(q.Get("status"))
	items, err := s.deps.Admin.ListSourcesPaged(r.Context(), status, q.Get("cursor"), limit)
	if err != nil {
		s.queryFailed(w, r, "E-07-07", err)
		return
	}
	out := make([]sourceJSON, 0, len(items))
	for _, x := range items {
		out = append(out, sourceToJSON(x))
	}
	var next *string
	if len(items) > 0 {
		last := items[len(items)-1]
		next = pageNext(len(items), limit, last.LastCheckedAt, last.ID.String())
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"items": out, "next_cursor": next})
}

// applyClassificationPatch 把请求体里的博客自填标签规范化后并入白名单 patch。
// 两处写路径（管理员改资料 / 认领人改资料）共用同一口径；文章 tag 的拒绝
// 仍由各 handler 自行处理（E-08-04），本函数只管 blog_tags。
func applyClassificationPatch(raw, patch map[string]any) error {
	if v, ok := raw["blog_tags"]; ok {
		t, _ := v.(string)
		ntags, err := submission.NormalizeBlogTags(t)
		if err != nil {
			return err
		}
		patch["blog_tags"] = ntags
	}
	return nil
}

// ---- POST /api/v1/admin/sources（F-08 B-08-03；表单无**文章 tag**，可带博客分类）----

type addSourceRequest struct {
	BlogName    string `json:"blog_name"`
	SiteURL     string `json:"site_url"`
	FeedURL     string `json:"feed_url"`
	Description string `json:"description"`
	BlogTags    string `json:"blog_tags"`
	Tags        any    `json:"tags"` // 文章 tag 出现即拒绝（E-08-04）
}

func (s *server) handleAdminAddSource(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.deps.Admin == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("admin store 未装配"))
		return
	}
	var body addSourceRequest
	decodeBody(r, &body)
	if body.Tags != nil {
		writeError(w, r, http.StatusBadRequest, "E-08-04", msgArticleTagReadOnly, nil)
		return
	}
	blogTags, err := submission.NormalizeBlogTags(body.BlogTags)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "E-08-02", msgBlogTagLimit, nil)
		return
	}
	body.BlogName = strings.TrimSpace(body.BlogName)
	body.SiteURL = strings.TrimSpace(body.SiteURL)
	body.FeedURL = strings.TrimSpace(body.FeedURL)
	if body.BlogName == "" || !validHTTPURL(body.SiteURL) || !validHTTPURL(body.FeedURL) {
		writeError(w, r, http.StatusBadRequest, "E-08-02", msgBlogFieldsRequired, nil)
		return
	}
	// 名称与简介沿用 X-01 §3 的公开资料上限，和入驻申请保持同一口径。
	if len([]rune(body.BlogName)) > 100 {
		writeError(w, r, http.StatusBadRequest, "E-08-02", msgBlogNameTooLong, nil)
		return
	}
	description := strings.TrimSpace(body.Description)
	if len([]rune(description)) > 500 {
		writeError(w, r, http.StatusBadRequest, "E-08-02", msgBlogIntroTooLong, nil)
		return
	}
	// 加源与入驻共用同一套自动检查（F-08 §4 / E-08-02）。
	if s.deps.FeedCheck != nil {
		res, err := s.deps.FeedCheck.Check(r.Context(), body.SiteURL, body.FeedURL)
		if err != nil || !res.Passed() {
			writeError(w, r, http.StatusBadRequest, "E-08-02", msgFeedUnparsablePrefix+feedCheckReason(res, err), nil)
			return
		}
		if res.NormalizedFeed != "" {
			body.FeedURL = res.NormalizedFeed
		}
	}
	_, taken, err := s.deps.Admin.IDByFeedURL(r.Context(), body.FeedURL)
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	if taken {
		writeError(w, r, http.StatusConflict, "E-08-03", msgFeedIncluded, nil)
		return
	}
	id := idgen.New()
	if err := s.deps.Admin.AddSource(r.Context(), id, body.BlogName, body.SiteURL,
		body.FeedURL, description, blogTags, s.nowUnix()); err != nil {
		writeError(w, r, http.StatusConflict, "E-08-03", msgFeedIncluded, nil)
		return
	}
	writeJSON(w, r, http.StatusCreated, map[string]any{"blog_id": id})
}

// ---- PATCH /api/v1/admin/sources/{id}（F-08 §6；不含文章 tags，含博客分类；feed_url 走验证）----

func (s *server) handleAdminPatchSource(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.deps.Admin == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("admin store 未装配"))
		return
	}
	id := chi.URLParam(r, "id")
	var raw map[string]any
	decodeBody(r, &raw)
	if _, has := raw["tags"]; has {
		writeError(w, r, http.StatusBadRequest, "E-08-04", msgArticleTagReadOnly, nil)
		return
	}
	patch := map[string]any{}

	// 博客自填分类单独规范化后写入，避免原始分隔符直接进入 DB。
	if err := applyClassificationPatch(raw, patch); err != nil {
		writeError(w, r, http.StatusBadRequest, "E-08-02", msgBlogTagLimit, nil)
		return
	}
	// feed_url 单独走 health.ChangeFeed 的即时验证（F-07 §6「同 feed 自改」），
	// 失败不覆盖原值；其余字段按白名单短 UPDATE。
	for _, k := range []string{"name", "site_url", "description", "status"} {
		if v, ok := raw[k]; ok {
			patch[k] = v
		}
	}
	if v, ok := raw["feed_url"]; ok {
		feed, _ := v.(string)
		if strings.TrimSpace(feed) == "" {
			writeError(w, r, http.StatusBadRequest, "E-07-03", msgNewFeedUnparsable, nil)
			return
		}
		if s.deps.Health == nil {
			patch["feed_url"] = feed // 未装配验证器时按资料字段处理（测试降级）
		} else {
			if _, err := s.deps.Health.ChangeFeed(r.Context(), model.SourceID(id), feed, "manual"); err != nil {
				if errors.Is(err, health.ErrFeedInvalid) {
					writeError(w, r, http.StatusBadRequest, "E-07-03", msgNewFeedUnparsable, nil)
					return
				}
				writeError(w, r, http.StatusNotFound, "E-07-07", msgSourceNotFound, nil)
				return
			}
		}
	}
	changed, err := s.deps.Admin.PatchSource(r.Context(), id, patch, s.nowUnix())
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	if !changed {
		// 空 patch 时 PatchSource 仍回报源是否存在（E-07-07）。
		writeError(w, r, http.StatusNotFound, "E-07-07", msgSourceNotFound, nil)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true})
}

// ---- POST /api/v1/admin/sources/{id}/retry（F-07 §6）----

func (s *server) handleAdminRetrySource(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.deps.Health == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("health useCase 未装配"))
		return
	}
	status, err := s.deps.Health.Retry(r.Context(), model.SourceID(chi.URLParam(r, "id")))
	if err != nil {
		writeError(w, r, http.StatusNotFound, "E-07-07", msgSourceNotFound, nil)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"status": string(status)})
}

// ---- POST /api/v1/admin/sources/{id}/offline（F-07 §6）----

func (s *server) handleAdminOfflineSource(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.deps.Health == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("health useCase 未装配"))
		return
	}
	if err := s.deps.Health.Offline(r.Context(), model.SourceID(chi.URLParam(r, "id"))); err != nil {
		writeError(w, r, http.StatusNotFound, "E-07-07", msgSourceNotFound, nil)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true})
}

// ---- 文章审核（迁移 0019）：全局开关 / 待审列表 / 批量通过 ----

// GET /api/v1/admin/settings/article-review → { enabled }
func (s *server) handleGetArticleReviewSetting(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.deps.Admin == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("admin store 未装配"))
		return
	}
	enabled, err := s.deps.Admin.ArticleReviewEnabled(r.Context())
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"enabled": enabled})
}

// PATCH /api/v1/admin/settings/article-review body { enabled: bool }
func (s *server) handleSetArticleReviewSetting(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.deps.Admin == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("admin store 未装配"))
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	decodeBody(r, &body)
	if body.Enabled == nil {
		writeError(w, r, http.StatusBadRequest, "E-08-02", msgEnabledRequired, nil)
		return
	}
	if err := s.deps.Admin.SetArticleReviewEnabled(r.Context(), *body.Enabled, s.nowUnix()); err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"enabled": *body.Enabled})
}

// GET /api/v1/admin/articles/pending?cursor=&limit= → 待审文章一页
type pendingArticleJSON struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	BlogID      string `json:"blog_id"`
	BlogName    string `json:"blog_name"`
	PublishedAt string `json:"published_at"`
}

func (s *server) handleAdminPendingArticles(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.deps.Admin == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("admin store 未装配"))
		return
	}
	q := r.URL.Query()
	limit := s.parseLimit(q.Get("limit"))
	items, err := s.deps.Admin.ListPendingArticles(r.Context(), q.Get("cursor"), limit)
	if err != nil {
		s.queryFailed(w, r, "E-08-01", err)
		return
	}
	blogIDs := make([]model.BlogID, 0, len(items))
	for _, a := range items {
		blogIDs = append(blogIDs, a.BlogID)
	}
	names, err := s.deps.Admin.NamesOf(r.Context(), blogIDs)
	if err != nil {
		s.queryFailed(w, r, "E-08-01", err)
		return
	}
	out := make([]pendingArticleJSON, 0, len(items))
	for _, a := range items {
		out = append(out, pendingArticleJSON{
			ID: a.ID.String(), Title: a.Title, URL: a.URL,
			BlogID: a.BlogID.String(), BlogName: names[a.BlogID],
			PublishedAt: iso(a.PublishedAt),
		})
	}
	var next *string
	if len(items) > 0 {
		last := items[len(items)-1]
		next = pageNext(len(items), limit, last.PublishedAt, last.ID.String())
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"items": out, "next_cursor": next})
}

// POST /api/v1/admin/articles/approve body { ids: string[] } → { approved: n }
func (s *server) handleAdminApproveArticles(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.deps.Admin == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("admin store 未装配"))
		return
	}
	var body struct {
		IDs []string `json:"ids"`
	}
	decodeBody(r, &body)
	ids := make([]model.ArticleID, 0, len(body.IDs))
	for _, id := range body.IDs {
		if v := strings.TrimSpace(id); v != "" {
			ids = append(ids, model.ArticleID(v))
		}
	}
	if len(ids) == 0 {
		writeError(w, r, http.StatusBadRequest, "E-08-02", msgApproveArticlesRequired, nil)
		return
	}
	approved, err := s.deps.Admin.ApproveArticles(r.Context(), ids)
	if err != nil {
		s.queryFailed(w, r, "E-08-01", err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"approved": approved})
}

// ---- PATCH /api/v1/blogs/{id}（F-03；名称/站点/简介 + 博客自填分类，不含文章 tag；仅认领人）----

func (s *server) handlePatchBlog(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if !s.ownedBlog(w, r, p, id) {
		return
	}
	var raw map[string]any
	decodeBody(r, &raw)
	if _, has := raw["tags"]; has {
		writeError(w, r, http.StatusBadRequest, "E-08-04", msgArticleTagReadOnly, nil)
		return
	}
	patch := map[string]any{}
	for _, k := range []string{"name", "site_url", "description"} {
		if v, ok := raw[k]; ok {
			patch[k] = v
		}
	}
	if err := applyClassificationPatch(raw, patch); err != nil {
		writeError(w, r, http.StatusBadRequest, "E-03-10", msgBlogTagLimit, nil)
		return
	}
	changed, err := s.deps.Admin.PatchSource(r.Context(), id, patch, s.nowUnix())
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	if !changed {
		writeError(w, r, http.StatusNotFound, "E-03-01", msgBlogNotFound, nil)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true})
}

// ---- PATCH /api/v1/blogs/{id}/feed（T-4.5 / F-07；复用 health.ChangeFeed）----

func (s *server) handleChangeFeed(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if !s.ownedBlog(w, r, p, id) {
		return
	}
	if s.deps.Health == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("health useCase 未装配"))
		return
	}
	var body struct {
		FeedURL string `json:"feed_url"`
	}
	decodeBody(r, &body)
	body.FeedURL = strings.TrimSpace(body.FeedURL)
	if !validHTTPURL(body.FeedURL) {
		writeError(w, r, http.StatusBadRequest, "E-07-02", msgAddressNotAllowed, nil)
		return
	}
	status, err := s.deps.Health.ChangeFeed(r.Context(), model.SourceID(id), body.FeedURL, "self")
	if err != nil {
		if errors.Is(err, health.ErrFeedInvalid) {
			writeError(w, r, http.StatusBadRequest, "E-07-03", msgNewFeedUnparsable, nil)
			return
		}
		writeError(w, r, http.StatusNotFound, "E-07-07", msgSourceNotFound, nil)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"status": string(status), "verified": true})
}

// ---- 自动检查结果的辅助（通过口径单源于 port.FeedCheckResult.Passed）----

func feedCheckReason(res port.FeedCheckResult, err error) string {
	if err != nil {
		return msgFeedCheckUnavailable
	}
	if !res.SiteReachable {
		return msgFeedSiteUnreachable
	}
	if !res.FeedParseable {
		return msgFeedUnparsableReason
	}
	if res.ArticleCount == 0 {
		return msgFeedNoArticles
	}
	return res.Reason
}

// validHTTPURL 只做入口层格式校验（绝对 http(s)）；SSRF 白名单由外呼侧
// rss.Client 负责（F-06 §6「不得单独实现一份」），这里不重复实现。
func validHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
