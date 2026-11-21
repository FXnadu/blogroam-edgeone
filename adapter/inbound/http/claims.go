package httpapi

// claims.go 实现 F-05 / T-4.3 / T-4.4 的认领端点。
//
// 关键约束（F-05 §6 / 需求「不接受客户端声明已验证」）：
//   - `/claims/{id}/verify` 由服务端现场抓取判定，请求体不携带任何「已验证」
//     声明；判定逻辑全在 claim.UseCase.Verify + 注入的 ChallengeVerifier。
//   - 人工兜底 decide 需要 role=admin；同一 handler 同时挂在 /admin/claims/*
//     与 /claims/* 两个路径，兼容 X-01 §2 与本轮任务列出的别名。
//   - 错误码按 F-05 E-05-xx；未登录统一 401 E-04-10。

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"blogroam/core/usecase/claim"
)

// claimError 把 claim 领域错误映射到 F-05 的 HTTP 状态 / 错误码。
func (s *server) claimError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, claim.ErrBlogNotFound):
		writeError(w, r, http.StatusNotFound, "E-05-03", msgClaimTargetMissing, nil)
	case errors.Is(err, claim.ErrAlreadyClaimed):
		writeError(w, r, http.StatusConflict, "E-05-02", msgClaimTaken, nil)
	case errors.Is(err, claim.ErrClaimNotFound):
		writeError(w, r, http.StatusNotFound, "E-05-04", msgClaimNotFound, nil)
	case errors.Is(err, claim.ErrForbidden):
		writeError(w, r, http.StatusForbidden, "E-05-04", msgClaimForbidden, nil)
	case errors.Is(err, claim.ErrInvalidMethod):
		writeError(w, r, http.StatusBadRequest, "E-05-01", msgClaimMethodInvalid, nil)
	case errors.Is(err, claim.ErrInvalidState):
		writeError(w, r, http.StatusConflict, "E-05-05", msgClaimStateConflict, nil)
	case errors.Is(err, claim.ErrNeedReason):
		writeError(w, r, http.StatusBadRequest, "E-05-05", msgClaimRejectReasonRequired, nil)
	case errors.Is(err, claim.ErrAlreadyDecided):
		writeError(w, r, http.StatusConflict, "E-05-05", msgClaimHandled, nil)
	default:
		s.queryFailed(w, r, "E-90-02", err)
	}
}

// ---- POST /api/v1/blogs/{id}/claims 与 POST /api/v1/claims（发起认领）----
// 两者共用同一 handler：blog_id 优先取路径参数，缺失时取请求体（别名形态）。

type createClaimRequest struct {
	BlogID string `json:"blog_id"`
	Method string `json:"method"`
}

func (s *server) handleCreateClaim(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Claims == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("claim useCase 未装配"))
		return
	}
	var body createClaimRequest
	decodeBody(r, &body)
	blogID := chi.URLParam(r, "id")
	if blogID == "" {
		blogID = strings.TrimSpace(body.BlogID)
	}
	method := strings.TrimSpace(body.Method)
	if method == "" {
		method = string(claim.MethodRSSChallenge) // F-05 v1 默认方式
	}
	c, err := s.deps.Claims.Create(r.Context(), p, blogID, claim.Method(method))
	if err != nil {
		s.claimError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusCreated, map[string]any{
		"claim_id": c.ID, "id": c.ID, "blog_id": c.BlogID,
		"method": string(c.Method), "challenge": c.Challenge,
		"status": string(c.Status), "created_at": iso(c.CreatedAt),
		"instructions": msgClaimInstructions,
	})
}

// ---- GET /api/v1/claims/{id}（查看自己的认领 / 管理员）----

func (s *server) handleGetClaim(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Claims == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("claim useCase 未装配"))
		return
	}
	c, err := s.deps.Claims.Get(r.Context(), p, chi.URLParam(r, "id"))
	if err != nil {
		s.claimError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, claimToJSON(c))
}

// ---- GET /api/v1/claims/mine（本人已认领的博客，个人中心）----

type mineClaimJSON struct {
	ClaimID   string  `json:"claim_id"`
	BlogID    string  `json:"blog_id"`
	BlogNo    *int64  `json:"blog_no"`
	Name      string  `json:"name"`
	SiteURL   string  `json:"site_url"`
	FeedURL   string  `json:"feed_url"`
	IconURL   *string `json:"icon_url"`
	Status    string  `json:"status"`
	ClaimedAt string  `json:"claimed_at"`
}

func (s *server) handleListMyClaims(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Claims == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("claim useCase 未装配"))
		return
	}
	limit := s.parseLimit(r.URL.Query().Get("limit"))
	items, err := s.deps.Claims.ListMine(r.Context(), p, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	out := make([]mineClaimJSON, 0, len(items))
	for _, it := range items {
		row := mineClaimJSON{
			ClaimID: it.ClaimID, BlogID: it.BlogID, Name: it.Name,
			SiteURL: it.SiteURL, FeedURL: it.FeedURL,
			Status: string(it.Status), ClaimedAt: iso(it.ClaimedAt),
		}
		if it.BlogNo > 0 {
			no := it.BlogNo
			row.BlogNo = &no
		}
		if it.IconURL != "" {
			icon := it.IconURL
			row.IconURL = &icon
		}
		out = append(out, row)
	}
	var next *string
	if len(items) > 0 {
		last := items[len(items)-1]
		next = pageNext(len(items), limit, last.ClaimedAt, last.ClaimID)
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"items": out, "next_cursor": next})
}

// ---- POST /api/v1/claims/{id}/verify（服务端抓取判定，不接受客户端声明）----

func (s *server) handleVerifyClaim(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Claims == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("claim useCase 未装配"))
		return
	}
	// 不读请求体：是否命中完全由服务端 ChallengeVerifier 现场抓取判定。
	c, err := s.deps.Claims.Verify(r.Context(), p, chi.URLParam(r, "id"))
	if err != nil {
		s.claimError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, claimToJSON(c))
}

// ---- POST /api/v1/claims/{id}/abandon（本人放弃，幂等）----

func (s *server) handleAbandonClaim(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Claims == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("claim useCase 未装配"))
		return
	}
	c, err := s.deps.Claims.Abandon(r.Context(), p, chi.URLParam(r, "id"))
	if err != nil {
		s.claimError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"id": c.ID, "status": string(c.Status)})
}

// ---- POST /api/v1/admin/claims/{id}/decide 与 POST /api/v1/claims/{id}/decide ----

func (s *server) handleDecideClaim(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	if s.deps.Claims == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("claim useCase 未装配"))
		return
	}
	var body decideRequest
	decodeBody(r, &body)
	c, err := s.deps.Claims.Decide(r.Context(), chi.URLParam(r, "id"), body.Approve, strings.TrimSpace(body.Reason))
	if err != nil {
		s.claimError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"id": c.ID, "status": string(c.Status)})
}
