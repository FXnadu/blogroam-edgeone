package httpapi

// following.go 实现 F-13 的关注端点（X-01 §2「关注」）：
//
//	GET    /api/v1/following               关注列表（含每博客最新一篇）
//	GET    /api/v1/following/articles      关注更新流（按发布时间倒序）
//	GET    /api/v1/following/{blog_id}     当前用户对某博客的关注状态
//	POST   /api/v1/following/{blog_id}     关注（幂等）
//	DELETE /api/v1/following/{blog_id}     取消关注（幂等）
//
// 全部需登录（401 E-04-10），响应不进 API 缓存（用户态，F-12 E-12-06）。
// 关注目标是博客（发布源）而不是账号，理由见 core/usecase/follow 包注释。

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"blogroam/core/model"
	"blogroam/core/usecase/follow"
)

// ---- 响应投影（字段形状见 F-13 §6 / testdata/api/v1/following*.json）----

type latestArticleJSON struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	PublishedAt string `json:"published_at"`
}

type followingItemJSON struct {
	BlogID        string             `json:"blog_id"`
	BlogNo        *int64             `json:"blog_no"`
	Name          string             `json:"name"`
	SiteURL       string             `json:"site_url"`
	IconURL       *string            `json:"icon_url"`
	Description   *string            `json:"description"`
	Status        string             `json:"status"`
	FollowedAt    string             `json:"followed_at"`
	LatestArticle *latestArticleJSON `json:"latest_article"`
}

type followStatusJSON struct {
	BlogID        string `json:"blog_id"`
	Following     bool   `json:"following"`
	FollowerCount int    `json:"follower_count"`
}

func followStatusToJSON(s follow.Status) followStatusJSON {
	return followStatusJSON{
		BlogID:        s.BlogID.String(),
		Following:     s.Following,
		FollowerCount: s.FollowerCount,
	}
}

func followingItemToJSON(it *follow.FollowedBlog) followingItemJSON {
	j := followingItemJSON{
		BlogID:     it.Blog.ID.String(),
		Name:       it.Blog.Name,
		SiteURL:    it.Blog.SiteURL,
		Status:     string(it.Blog.Status),
		FollowedAt: iso(it.FollowedAt),
	}
	if it.Blog.No > 0 {
		no := it.Blog.No
		j.BlogNo = &no
	}
	if it.Blog.IconURL != "" {
		icon := it.Blog.IconURL
		j.IconURL = &icon
	}
	if it.Blog.Description != "" {
		desc := it.Blog.Description
		j.Description = &desc
	}
	if it.LatestArticle != nil {
		j.LatestArticle = &latestArticleJSON{
			ID:          it.LatestArticle.ID.String(),
			Title:       it.LatestArticle.Title,
			URL:         it.LatestArticle.URL,
			PublishedAt: iso(it.LatestArticle.PublishedAt),
		}
	}
	return j
}

// ---- 错误映射 ----

// writeFollowError 把用例错误映射为 X-03 错误体；返回 true 表示已写出响应。
func (s *server) writeFollowError(w http.ResponseWriter, r *http.Request, err error) {
	userID := ""
	if p, ok := PrincipalFrom(r.Context()); ok {
		userID = p.ID.String()
	}
	blogID := chi.URLParam(r, "blog_id")
	switch {
	case errors.Is(err, follow.ErrBlogNotFound):
		writeError(w, r, http.StatusNotFound, "E-03-01", msgBlogNotFound, nil)
	case errors.Is(err, follow.ErrBlogOffline):
		logger().Info("follow_rejected_offline", "feature", "F-13", "request_id", requestIDOf(r),
			"user_id", userID, "blog_id", blogID)
		writeError(w, r, http.StatusConflict, "E-13-02", msgFollowBlogOffline, nil)
	case errors.Is(err, follow.ErrLimitReached):
		logger().Warn("follow_limit_reached", "feature", "F-13", "request_id", requestIDOf(r),
			"user_id", userID, "blog_id", blogID)
		writeError(w, r, http.StatusConflict, "E-13-01", msgFollowLimitReached, nil)
	default:
		s.queryFailed(w, r, "E-90-02", err)
	}
}

// ---- GET /api/v1/following ----

func (s *server) handleListFollowing(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Follow == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("follow useCase 未装配"))
		return
	}
	q := follow.PageQuery{
		Cursor: r.URL.Query().Get("cursor"),
		Limit:  s.parseLimit(r.URL.Query().Get("limit")),
	}
	items, total, err := s.deps.Follow.List(r.Context(), p.ID, q)
	if err != nil {
		s.writeFollowError(w, r, err)
		return
	}
	out := make([]followingItemJSON, 0, len(items))
	for _, it := range items {
		out = append(out, followingItemToJSON(it))
	}
	var next *string
	if len(items) > 0 {
		last := items[len(items)-1]
		next = pageNext(len(items), q.Limit, last.FollowedAt, last.Blog.ID.String())
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"items":       out,
		"next_cursor": next,
		"total":       total,
	})
}

// ---- GET /api/v1/following/articles ----

func (s *server) handleFollowingArticles(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Follow == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("follow useCase 未装配"))
		return
	}
	q := follow.PageQuery{
		Cursor: r.URL.Query().Get("cursor"),
		Limit:  s.parseLimit(r.URL.Query().Get("limit")),
		// blog_id 可选：关注页点某个博主时只看它的文章；不传即全部。
		BlogID: model.BlogID(r.URL.Query().Get("blog_id")),
	}
	articles, err := s.deps.Follow.Updates(r.Context(), p.ID, q)
	if err != nil {
		s.writeFollowError(w, r, err)
		return
	}

	// 卡片投影需要 blog_name / blog_icon_url / blog_no；组合根注入 Directory 后
	// 批量取，避免 N+1。单测未注入时回落空映射（仍保持契约字段存在）。
	names := map[model.BlogID]string{}
	icons := map[model.BlogID]string{}
	nos := map[model.BlogID]int64{}
	if s.deps.Directory != nil {
		ids := blogIDs(articles)
		if names, err = s.deps.Directory.NamesOf(r.Context(), ids); err != nil {
			s.queryFailed(w, r, "E-90-02", err)
			return
		}
		if icons, err = s.deps.Directory.IconsOf(r.Context(), ids); err != nil {
			s.queryFailed(w, r, "E-90-02", err)
			return
		}
		if nos, err = s.deps.Directory.NosOf(r.Context(), ids); err != nil {
			s.queryFailed(w, r, "E-90-02", err)
			return
		}
	}
	cards := s.cards(articles, names, icons, nos)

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
		"next_cursor": nextCursor(articles, q.Limit),
		"day_groups":  days,
	})
}

// ---- GET /api/v1/following/{blog_id} ----

func (s *server) handleFollowStatus(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Follow == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("follow useCase 未装配"))
		return
	}
	st, err := s.deps.Follow.Status(r.Context(), p.ID, model.BlogID(chi.URLParam(r, "blog_id")))
	if err != nil {
		s.writeFollowError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, followStatusToJSON(st))
}

// ---- POST /api/v1/following/{blog_id} ----

func (s *server) handleFollow(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Follow == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("follow useCase 未装配"))
		return
	}
	st, err := s.deps.Follow.Follow(r.Context(), p.ID, model.BlogID(chi.URLParam(r, "blog_id")))
	if err != nil {
		s.writeFollowError(w, r, err)
		return
	}
	if st.Changed {
		logger().Info("follow_created", "feature", "F-13", "request_id", requestIDOf(r),
			"user_id", p.ID.String(), "blog_id", st.BlogID.String(), "follower_count", st.FollowerCount)
	}
	writeJSON(w, r, http.StatusOK, followStatusToJSON(st))
}

// ---- DELETE /api/v1/following/{blog_id} ----

func (s *server) handleUnfollow(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Follow == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("follow useCase 未装配"))
		return
	}
	st, err := s.deps.Follow.Unfollow(r.Context(), p.ID, model.BlogID(chi.URLParam(r, "blog_id")))
	if err != nil {
		s.writeFollowError(w, r, err)
		return
	}
	if st.Changed {
		logger().Info("follow_removed", "feature", "F-13", "request_id", requestIDOf(r),
			"user_id", p.ID.String(), "blog_id", st.BlogID.String(), "follower_count", st.FollowerCount)
	}
	writeJSON(w, r, http.StatusOK, followStatusToJSON(st))
}
