package httpapi

// submissions.go 实现 F-06 / T-4.1 / T-4.2 的入驻端点与审核决定。
//
// 关键约束：表单**不含 tag（文章派生 tag）**，出现即拒绝（F-2.5 / F-10）；
// 但含 blog_type / blog_tags 两个**博客自填分类**字段（迁移 0010，需求 v0.3），
// 二者数据源不同、互不覆盖。通过即已认领由 submission.UseCase 的 Approve
// 单事务保证；自动检查外呼由注入的 FeedChecker 承担，handler 不发网络。
// decide 同时挂在 /admin/submissions/*（X-01 §2）与 /submissions/*（任务别名）。

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"blogroam/core/usecase/submission"
)

// decideRequest 是审核决定请求体（F-06 §6 / F-08 §6）；reason 在拒绝时必填。
// BlogType / BlogTags 用指针区分「未提交」与「显式清空」，供管理员审核时修正分类。
type decideRequest struct {
	Approve  bool    `json:"approve"`
	Reason   string  `json:"reason"`
	BlogType *string `json:"blog_type,omitempty"`
	BlogTags *string `json:"blog_tags,omitempty"`
}

func (s *server) submissionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, submission.ErrInvalidInput):
		writeError(w, r, http.StatusBadRequest, "E-06-01", "请填写有效的站点 / Feed 地址与博客名称", nil)
	case errors.Is(err, submission.ErrFeedCheck):
		writeError(w, r, http.StatusBadRequest, "E-06-02", "自动检查无法完成，请稍后重试", nil)
	case errors.Is(err, submission.ErrDuplicateFeed):
		writeError(w, r, http.StatusConflict, "E-06-05", "该 Feed 已在审核或已收录", nil)
	case errors.Is(err, submission.ErrForbidden):
		writeError(w, r, http.StatusForbidden, "E-06-04", "无权操作该申请", nil)
	case errors.Is(err, submission.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "E-06-07", "申请不存在", nil)
	case errors.Is(err, submission.ErrInvalidState):
		writeError(w, r, http.StatusConflict, "E-06-06", "当前状态不可修改", nil)
	case errors.Is(err, submission.ErrNeedReason):
		writeError(w, r, http.StatusBadRequest, "E-06-07", "请填写拒绝原因", nil)
	case errors.Is(err, submission.ErrAlreadyDecided):
		writeError(w, r, http.StatusConflict, "E-06-07", "该申请已处理", nil)
	default:
		s.queryFailed(w, r, "E-90-02", err)
	}
}

// formRequest 是入驻表单（**没有文章 tag**；有博客自填分类）。
type formRequest struct {
	BlogName    string `json:"blog_name"`
	SiteURL     string `json:"site_url"`
	FeedURL     string `json:"feed_url"`
	AuthorName  string `json:"author_name"`
	Description string `json:"description"`
	Contact     string `json:"contact"`
	BlogType    string `json:"blog_type"`
	BlogTags    string `json:"blog_tags"`
	Tags        any    `json:"tags"` // 文章 tag 出现即拒绝（F-2.5），与自填分类不同
}

func formInput(b formRequest) submission.Input {
	return submission.Input{
		BlogName: b.BlogName, SiteURL: b.SiteURL, FeedURL: b.FeedURL,
		AuthorName: b.AuthorName, Description: b.Description, Contact: b.Contact,
		BlogType: b.BlogType, BlogTags: b.BlogTags,
	}
}

// ---- POST /api/v1/submissions（提交入驻，同步自动检查）----

func (s *server) handleCreateSubmission(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireLogin(w, r)
	if !ok {
		return
	}
	if s.deps.Submissions == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("submission useCase 未装配"))
		return
	}
	var body formRequest
	decodeBody(r, &body)
	if body.Tags != nil || body.BlogName == "" {
		writeError(w, r, http.StatusBadRequest, "E-06-01", "请填写有效的站点 / Feed 地址与博客名称", nil)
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
		out = append(out, submissionToJSON(x))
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
	writeJSON(w, r, http.StatusOK, submissionToJSON(x))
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
		writeError(w, r, http.StatusBadRequest, "E-06-01", "文章 tag 由 feed 生成，不可写入；博客分类请用 blog_type / blog_tags", nil)
		return
	}
	fields := map[string]string{}
	for _, k := range []string{"blog_name", "site_url", "feed_url", "author_name", "description", "contact", "blog_type", "blog_tags"} {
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
	writeJSON(w, r, http.StatusOK, submissionToJSON(x))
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
	if body.BlogType != nil || body.BlogTags != nil {
		classification = &submission.Classification{BlogType: body.BlogType, BlogTags: body.BlogTags}
	}
	x, err := s.deps.Submissions.DecideWithClassification(r.Context(), chi.URLParam(r, "id"), p.ID.String(),
		body.Approve, body.Reason, classification)
	if err != nil {
		s.submissionError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"id": x.ID, "status": string(x.Status)})
}
