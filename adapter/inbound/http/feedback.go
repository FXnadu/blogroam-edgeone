package httpapi

// feedback.go 实现 F-15 / T-9.1 的问题反馈端点。
//
// 关键约束：**匿名可提**。报 bug 的主力是还没账号的读者，加登录门槛等于
// 把最有价值的反馈挡在门外；代价是必须靠严格档限流（X-01 §3）+ 写操作
// 同源校验（X-04 S-04）+ 正文长度上限压住灌水。
//
// 本端点不建业务表：一条反馈即一条 kind=bug_report 的 outbox 记录，由 serve
// 的发信 worker 投递到站方邮箱（F-15 §5）。handler 不发网络、不碰 SMTP。
// user_agent 只从请求头取，不进请求体白名单——它用于排障，不是客户端可自报字段。

import (
	"errors"
	"net/http"

	"blogroam/core/usecase/feedback"
)

// feedbackRequest 是反馈表单（F-15 §4）。字段一律可选解码：非法 / 空 body
// 与缺字段统一落到用例的同一份校验（同 handleMagicLink 忽略解码错误的口径）。
type feedbackRequest struct {
	Category string `json:"category"`
	Content  string `json:"content"`
	Contact  string `json:"contact"`
	PageURL  string `json:"page_url"`
}

// ---- POST /api/v1/feedback（匿名提交，严格档限流）----

func (s *server) handleCreateFeedback(w http.ResponseWriter, r *http.Request) {
	if s.deps.Feedback == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("feedback useCase 未装配"))
		return
	}
	var body feedbackRequest
	decodeBody(r, &body)
	id, err := s.deps.Feedback.Submit(r.Context(), feedback.Input{
		Category:  body.Category,
		Content:   body.Content,
		Contact:   body.Contact,
		PageURL:   body.PageURL,
		UserAgent: r.UserAgent(),
	})
	if err != nil {
		switch {
		case errors.Is(err, feedback.ErrCategoryInvalid):
			writeError(w, r, http.StatusBadRequest, "E-15-01", msgFeedbackCategoryRequired, nil)
		case errors.Is(err, feedback.ErrContentInvalid):
			writeError(w, r, http.StatusBadRequest, "E-15-02",
				msgFeedbackContentInvalid, nil)
		case errors.Is(err, feedback.ErrContactInvalid):
			writeError(w, r, http.StatusBadRequest, "E-15-03",
				msgFeedbackContactInvalid, nil)
		case errors.Is(err, feedback.ErrPageURLInvalid):
			writeError(w, r, http.StatusBadRequest, "E-15-04",
				msgFeedbackPageURLTooLong, nil)
		case errors.Is(err, feedback.ErrNotConfigured):
			// 装配缺陷：反馈没有去处。明确 503，不静默收下（那等于丢信）。
			writeError(w, r, http.StatusServiceUnavailable, "E-15-05",
				msgFeedbackUnavailable, nil)
		default:
			s.queryFailed(w, r, "E-90-02", err)
		}
		return
	}
	// 编号回给访客：成功页展示它，回信时带上即可对上这条 outbox 记录。
	// 日志只留编号与类别，正文、联系邮箱与页面地址都属于用户内容，不进日志。
	logger().Info("feedback_enqueued", "feature", "F-15",
		"feedback_id", id, "category", body.Category)
	writeJSON(w, r, http.StatusOK, map[string]any{
		"accepted":    true,
		"feedback_id": id,
	})
}
