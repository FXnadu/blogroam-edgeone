package httpapi

// blocks.go 实现 F-14 的隐藏博客端点（X-01 v1.5 §2「隐藏」）：
//
//	GET    /api/v1/blocks               我的隐藏清单（不分页）
//	POST   /api/v1/blocks/{blog_id}     隐藏（幂等）
//	DELETE /api/v1/blocks/{blog_id}     取消隐藏（幂等）
//
// 全部需登录（401 E-04-10），用户态响应不进 API 缓存（F-12 E-12-06，
// /api/v1/blocks 已列入 uncacheablePrefixes）。隐藏关系是 per (user_id, blog_id)
// 的三态之一，完全私密：不产生对外计数、名单或排行榜（F-14 §1 / §9）。
//
// 注意：/api/v1/feed 契约、SQL 与缓存一字不改。被隐藏源的文章仍照常返回，
// 前端按天折叠属呈现层行为（F-14 §4.1 / UC-14-07）。

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"blogroam/core/model"
	"blogroam/core/usecase/relation"
)

// blockItemJSON 是隐藏清单的一项；不返回 state（清单本身隐含 blocked），
// 也不返回任何文章 / 摘要，更不能出现「谁隐藏了我」一类反向信息。
type blockItemJSON struct {
	BlogID         string `json:"blog_id"`
	BlogNo         *int64 `json:"blog_no"`
	BlogName       string `json:"blog_name"`
	StateChangedAt string `json:"state_changed_at"`
}

// writeBlockError 把三态用例错误映射为 X-03 错误体。
// 「目标不存在」沿用 F-13 先例的 404 E-03-01，不用 409。
func (s *server) writeBlockError(w http.ResponseWriter, r *http.Request, err error) {
	userID := ""
	if p, ok := PrincipalFrom(r.Context()); ok {
		userID = p.ID.String()
	}
	blogID := chi.URLParam(r, "blog_id")
	switch {
	case errors.Is(err, relation.ErrBlogNotFound):
		writeError(w, r, http.StatusNotFound, "E-03-01", msgBlogNotFound, nil)
	case errors.Is(err, relation.ErrBlogOffline):
		logger().Info("block_rejected_offline", "feature", "F-14", "request_id", requestIDOf(r),
			"user_id", userID, "blog_id", blogID)
		writeError(w, r, http.StatusConflict, "E-14-02", msgBlockBlogUnavailable, nil)
	case errors.Is(err, relation.ErrLimitReached):
		logger().Warn("block_limit_reached", "feature", "F-14", "request_id", requestIDOf(r),
			"user_id", userID, "blog_id", blogID)
		writeError(w, r, http.StatusConflict, "E-14-01", msgBlockLimitReached, nil)
	default:
		s.queryFailed(w, r, "E-90-02", err)
	}
}

// ---- GET /api/v1/blocks ----
// X-01 §1.1：列表包络；本端点是唯一不分页的列表，next_cursor 恒 null。
func (s *server) handleListBlocks(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Blocks == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("relation useCase 未装配"))
		return
	}
	items, total, err := s.deps.Blocks.List(r.Context(), p.ID)
	if err != nil {
		s.writeBlockError(w, r, err)
		return
	}
	out := make([]blockItemJSON, 0, len(items))
	for _, it := range items {
		row := blockItemJSON{
			BlogID:         it.BlogID.String(),
			BlogName:       it.Name,
			StateChangedAt: iso(it.ChangedAt),
		}
		if it.No > 0 {
			no := it.No
			row.BlogNo = &no
		}
		out = append(out, row)
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"items":       out,
		"next_cursor": nil,
		"total":       total,
	})
}

// ---- POST /api/v1/blocks/{blog_id} ----
func (s *server) handleBlock(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Blocks == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("relation useCase 未装配"))
		return
	}
	res, err := s.deps.Blocks.Block(r.Context(), p.ID, model.BlogID(chi.URLParam(r, "blog_id")))
	if err != nil {
		s.writeBlockError(w, r, err)
		return
	}
	if res.Changed {
		logger().Info("blog_hidden", "feature", "F-14", "request_id", requestIDOf(r),
			"user_id", p.ID.String(), "blog_id", res.BlogID.String())
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"state": string(res.State)})
}

// ---- DELETE /api/v1/blocks/{blog_id} ----
func (s *server) handleUnblock(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Blocks == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("relation useCase 未装配"))
		return
	}
	res, err := s.deps.Blocks.Unblock(r.Context(), p.ID, model.BlogID(chi.URLParam(r, "blog_id")))
	if err != nil {
		s.writeBlockError(w, r, err)
		return
	}
	if res.Changed {
		logger().Info("blog_unhidden", "feature", "F-14", "request_id", requestIDOf(r),
			"user_id", p.ID.String(), "blog_id", res.BlogID.String())
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"state": string(res.State)})
}
