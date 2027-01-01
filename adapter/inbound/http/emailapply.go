package httpapi

// emailapply.go 实现「发邮件提交博客入驻」端点。
//
// 关键约束：**匿名可提**。这是免注册的第二种提交方式，加登录门槛等于把
// 最省事的路径堵死；代价是必须靠严格档限流（X-01 §3）+ 写操作同源校验
// （X-04 S-04）+ 字段长度上限压住灌水。
//
// 本端点不建业务表：一条申请 = 一条 kind=email_apply 的 outbox 记录，由
// serve 的发信 worker 投到站方邮箱。handler 不发网络、不碰 SMTP。
// UserAgent 只从请求头取，不进请求体白名单——它用于排障，不是客户端
// 可自报字段。
//
// 响应只有申请编号，没有会话 / 归属验证码：邮箱只用于站方回信，博客
// 归属仍由人工回信后引导的既有 challenge 机制决定。

import (
	"errors"
	"net/http"

	"blogroam/core/usecase/emailapply"
)

// emailApplyRequest 只有一段自由文本：用户在页面大文本框里写清申请信息，
// 后端不解析原文（自由文本不可可靠结构化），原样入 outbox 交人工阅读。
// 空 body / 非法 JSON 统一落到用例的同一份校验（同 feedback 口径）。
type emailApplyRequest struct {
	Content string `json:"content"`
}

// ---- POST /api/v1/email-apply（匿名提交，严格档限流）----

func (s *server) handleCreateEmailApply(w http.ResponseWriter, r *http.Request) {
	if s.deps.EmailApply == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("emailapply useCase 未装配"))
		return
	}
	var body emailApplyRequest
	decodeBody(r, &body)
	id, err := s.deps.EmailApply.Submit(r.Context(), emailapply.Input{
		Content:   body.Content,
		UserAgent: r.UserAgent(),
	})
	if err != nil {
		switch {
		case errors.Is(err, emailapply.ErrContentEmpty):
			writeError(w, r, http.StatusBadRequest, "E-16-01", msgEmailApplyContentEmpty, nil)
		case errors.Is(err, emailapply.ErrContentTooLong):
			writeError(w, r, http.StatusBadRequest, "E-16-02", msgEmailApplyContentTooLong, nil)
		case errors.Is(err, emailapply.ErrNotConfigured):
			// 装配缺陷：申请没有去处。明确 503，不静默收下（那等于丢信）。
			writeError(w, r, http.StatusServiceUnavailable, "E-16-03", msgEmailApplyUnavailable, nil)
		default:
			s.queryFailed(w, r, "E-90-02", err)
		}
		return
	}
	// 日志只留编号，不留邮箱与博客资料（用户内容不进日志）。
	logger().Info("email_apply_enqueued", "feature", "免注册入驻", "application_id", id)
	writeJSON(w, r, http.StatusOK, map[string]any{
		"accepted":      true,
		"application_id": id,
	})
}
