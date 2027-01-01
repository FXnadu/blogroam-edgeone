package httpapi

// submissions.go 实现 F-06 / T-4.1 / T-4.2 的入驻端点与审核决定。
//
// 关键约束：表单**不含 tag（文章派生 tag）**，出现即拒绝（F-2.5 / F-10）；
// 但含 blog_tags **博客自填标签**字段（迁移 0016），与文章 tag 数据源不同、
// 互不覆盖。通过即已认领由 submission.UseCase 的 Approve
// 单事务保证；自动检查外呼由注入的 FeedChecker 承担，handler 不发网络。
// decide 同时挂在 /admin/submissions/*（X-01 §2）与 /submissions/*（任务别名）。

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"blogroam/core/usecase/submission"
)

// decideRequest 是审核决定请求体（F-06 §6 / F-08 §6）；reason 在拒绝时必填。
// BlogTags 用指针区分「未提交」与「显式清空」，供管理员审核时修正标签。
type decideRequest struct {
	Approve  bool    `json:"approve"`
	Reason   string  `json:"reason"`
	BlogTags *string `json:"blog_tags,omitempty"`
}

func (s *server) submissionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, submission.ErrInvalidInput):
		writeError(w, r, http.StatusBadRequest, "E-06-01", msgSubmissionFieldsRequired, nil)
	case errors.Is(err, submission.ErrFeedCheck):
		writeError(w, r, http.StatusBadRequest, "E-06-02", msgAutoCheckFailed, nil)
	case errors.Is(err, submission.ErrDuplicateFeed):
		writeError(w, r, http.StatusConflict, "E-06-05", msgFeedDuplicateOrInReview, nil)
	case errors.Is(err, submission.ErrForbidden):
		writeError(w, r, http.StatusForbidden, "E-06-04", msgNoApplicationAccess, nil)
	case errors.Is(err, submission.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "E-06-07", msgApplicationNotFound, nil)
	case errors.Is(err, submission.ErrInvalidState):
		writeError(w, r, http.StatusConflict, "E-06-06", msgApplicationStateLocked, nil)
	case errors.Is(err, submission.ErrNeedReason):
		writeError(w, r, http.StatusBadRequest, "E-06-07", msgApplicationRejectReasonRequired, nil)
	case errors.Is(err, submission.ErrAlreadyDecided):
		writeError(w, r, http.StatusConflict, "E-06-07", msgApplicationHandled, nil)
	case errors.Is(err, submission.ErrDomainMismatch):
		writeError(w, r, http.StatusBadRequest, "E-06-12",
			msgDomainMismatch, nil)
	case errors.Is(err, submission.ErrOwnershipUnverified):
		writeError(w, r, http.StatusConflict, "E-06-13",
			msgOwnershipUnverified, nil)
	case errors.Is(err, submission.ErrOwnershipFetchFailed):
		writeError(w, r, http.StatusBadRequest, "E-06-14", msgOwnershipFetchFailed, nil)
	case errors.Is(err, submission.ErrInvalidMethod):
		writeError(w, r, http.StatusBadRequest, "E-06-01", msgOwnershipMethodInvalid, nil)
	default:
		s.queryFailed(w, r, "E-90-02", err)
	}
}

// formRequest 是入驻表单（**没有文章 tag**；有博客自填分类）。
// Email 是免注册入驻新增字段：未登录提交时用它静默建号并发送验证码邮件；
// 已登录会话在场时忽略此字段，身份一律以会话为准（防冒用他人邮箱建号）。
type formRequest struct {
	BlogName    string `json:"blog_name"`
	SiteURL     string `json:"site_url"`
	FeedURL     string `json:"feed_url"`
	IconURL     string `json:"icon_url"`
	AuthorName  string `json:"author_name"`
	Description string `json:"description"`
	Contact     string `json:"contact"`
	BlogTags    string `json:"blog_tags"`
	Email       string `json:"email"` // v0.3 起忽略：身份只认令牌，不接受自报邮箱
	Tags        any    `json:"tags"`  // 文章 tag 出现即拒绝（F-2.5），与自填分类不同
}

func formInput(b formRequest) submission.Input {
	return submission.Input{
		BlogName: b.BlogName, SiteURL: b.SiteURL, FeedURL: b.FeedURL, IconURL: b.IconURL,
		AuthorName: b.AuthorName, Description: b.Description, Contact: b.Contact,
		BlogTags: b.BlogTags,
	}
}

// ---- POST /api/v1/submissions（提交入驻，同步自动检查）----

func (s *server) handleCreateSubmission(w http.ResponseWriter, r *http.Request) {
	if s.deps.Submissions == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("submission useCase 未装配"))
		return
	}
	var body formRequest
	decodeBody(r, &body)
	if body.Tags != nil || body.BlogName == "" {
		writeError(w, r, http.StatusBadRequest, "E-06-01", msgSubmissionFieldsRequired, nil)
		return
	}

	// v0.3：无账号、无静默建号。申请人先在 /email/verify 拿验证链接，
	// 点开后由 /edit/{token} 换取令牌，随本次请求出示；body.email 一律忽略
	// （防冒用他人邮箱建归属）。
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	x, cr, err := s.deps.Submissions.Create(r.Context(), p, formInput(body))
	if err != nil {
		s.submissionError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusCreated, map[string]any{
		"id": x.ID, "status": string(x.Status), "auto_check_result": cr,
	})
}

// ---- GET /api/v1/submissions/mine（我的申请）----

func (s *server) handleListMineSubmissions(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Submissions == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("submission useCase 未装配"))
		return
	}
	limit := s.parseLimit(r.URL.Query().Get("limit"))
	items, err := s.deps.Submissions.ListMine(r.Context(), p, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	out := make([]submissionJSON, 0, len(items))
	for _, x := range items {
		out = append(out, submissionToJSON(x, true)) // ListMine 按 user_id 过滤，必是本人
	}
	var next *string
	if len(items) > 0 {
		next = pageNext(len(items), limit, items[len(items)-1].CreatedAt, items[len(items)-1].ID)
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"items": out, "next_cursor": next})
}

// ---- GET /api/v1/submissions/{id}（本人 / 管理员查看）----

func (s *server) handleGetSubmission(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Submissions == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("submission useCase 未装配"))
		return
	}
	x, err := s.deps.Submissions.Get(r.Context(), p, chi.URLParam(r, "id"))
	if err != nil {
		s.submissionError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, submissionToJSON(x, x.OwnerEmail == p.Email))
}

// ---- POST /api/v1/submissions/{id}/ownership（发起归属验证，签发一次性凭证）----

// ownershipRequest 只带验证方式；**不接受客户端声明的验证结果**（F-06 §7）。
type ownershipRequest struct {
	Method string `json:"method"`
}

func (s *server) handleIssueSubmissionOwnership(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Submissions == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("submission useCase 未装配"))
		return
	}
	var body ownershipRequest
	decodeBody(r, &body)
	method := strings.TrimSpace(body.Method)
	if method == "" {
		method = submission.MethodRSSChallenge // 与 F-05 同默认
	}
	x, err := s.deps.Submissions.IssueOwnership(r.Context(), p, chi.URLParam(r, "id"), method)
	if err != nil {
		s.submissionError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"id": x.ID, "status": string(x.Status),
		"ownership_method": x.ChallengeMethod, "challenge": x.Challenge,
		"instructions": msgSubmissionInstructions,
	})
}

// ---- POST /api/v1/submissions/{id}/ownership/verify（服务端抓取判定）----

func (s *server) handleVerifySubmissionOwnership(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Submissions == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("submission useCase 未装配"))
		return
	}
	// 不读请求体：是否命中完全由服务端 ChallengeVerifier 现场抓取判定。
	id := chi.URLParam(r, "id")
	x, verified, err := s.deps.Submissions.VerifyOwnership(r.Context(), p, id)
	if err != nil {
		s.submissionError(w, r, err)
		return
	}
	var verifiedAt *string
	if x.OwnershipVerifiedAt > 0 {
		v := iso(x.OwnershipVerifiedAt)
		verifiedAt = &v
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"id":                    x.ID,
		"status":                string(x.Status),
		"verified":              verified,
		"ownership_method":      x.ChallengeMethod,
		"ownership_verified_at": verifiedAt,
	})
}

// ---- PATCH /api/v1/submissions/{id}（修改草稿 / 被拒申请）----

func (s *server) handlePatchSubmission(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Submissions == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("submission useCase 未装配"))
		return
	}
	var raw map[string]any
	decodeBody(r, &raw)
	if _, has := raw["tags"]; has {
		writeError(w, r, http.StatusBadRequest, "E-06-01", msgArticleTagReadOnly, nil)
		return
	}
	fields := map[string]string{}
	for _, k := range []string{"blog_name", "site_url", "feed_url", "icon_url", "author_name", "description", "contact", "blog_tags"} {
		if v, ok := raw[k]; ok {
			if s, ok := v.(string); ok {
				fields[k] = s
			}
		}
	}
	x, err := s.deps.Submissions.Patch(r.Context(), p, chi.URLParam(r, "id"), fields)
	if err != nil {
		s.submissionError(w, r, err)
		return
	}
	// ownedEditable 只放行本人，凭证可回给申请人。
	writeJSON(w, r, http.StatusOK, submissionToJSON(x, true))
}

// ---- POST /api/v1/submissions/{id}/resubmit（修改后重提）----

func (s *server) handleResubmitSubmission(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Submissions == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("submission useCase 未装配"))
		return
	}
	x, cr, err := s.deps.Submissions.Resubmit(r.Context(), p, chi.URLParam(r, "id"))
	if err != nil {
		s.submissionError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"id": x.ID, "status": string(x.Status), "auto_check_result": cr,
	})
}

// ---- POST /api/v1/admin/submissions/{id}/decide 与 POST /api/v1/submissions/{id}/decide ----

func (s *server) handleDecideSubmission(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	if s.deps.Submissions == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("submission useCase 未装配"))
		return
	}
	var body decideRequest
	decodeBody(r, &body)
	var classification *submission.Classification
	if body.BlogTags != nil {
		classification = &submission.Classification{BlogTags: body.BlogTags}
	}
	x, err := s.deps.Submissions.DecideWithClassification(r.Context(), chi.URLParam(r, "id"), p.Email,
		body.Approve, body.Reason, classification)
	if err != nil {
		s.submissionError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"id": x.ID, "status": string(x.Status)})
}
