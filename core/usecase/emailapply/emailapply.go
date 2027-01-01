// Package emailapply 承载「发邮件提交博客入驻」用例。
//
// 这是免注册的第二种提交方式：用户在一个文本框里自由写明博客信息，后端
// 不建 submission 行、不发验证码、不下发会话，也不去解析用户原文（自由
// 文本不可可靠结构化），只把全文原样写成一条 kind=email_apply 的
// notification_outbox，由 serve 的发信 worker 投到站方邮箱，由人阅读后
// 人工核对收录。
//
// 与 feedback（F-15）同构：方向是「访客 → 站方」，收件人是配置项而非用户
// 身份，站内提示不写，邮箱本身即归档。不建业务表的理由同 feedback：
// 唯一消费者是人、通道是邮件，outbox 自带重试与幂等，复用即得到「SMTP
// 抖动不丢申请」。
//
// 联系邮箱由用户写进正文，不进任何公开渠道（RSS / DNS / 页面），因此没有
// 所有权验证环节；博客归属仍由回信后引导的既有 challenge 机制决定。
//
// 本包只依赖 core/model 与 core/port；持久化与发信都不在本包。
package emailapply

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"blogroam/core/model"
	"blogroam/core/port"
)

var (
	// ErrContentEmpty 表示用户没写任何内容（E-16-01）。
	ErrContentEmpty = errors.New("emailapply: 申请内容为空")
	// ErrContentTooLong 表示内容超过上限（E-16-02）。
	ErrContentTooLong = errors.New("emailapply: 申请内容过长")
	// ErrNotConfigured 表示站方收件邮箱未配置（E-16-03）。
	// 装配缺陷而非用户过错：不静默丢弃，也不假装收到。
	ErrNotConfigured = errors.New("emailapply: 未配置站方收件邮箱")
)

// 长度约束按**字符**计，与 feedback / submission 同口径。
const (
	maxContentRunes   = 8000
	maxUserAgentRunes = 200
)

// NoticeWriter 只写入队（notify.UseCase 结构性满足）。
type NoticeWriter interface {
	Notify(ctx context.Context, kind model.OutboxKind, refID, recipient, payload string, channel model.OutboxChannel) error
}

// Input 是邮件提交的原始入参。UserAgent 由入口层从请求头带入、
// 不是客户端可自报字段——只用于排障，不参与判定。
type Input struct {
	Content   string
	UserAgent string
}

// Application 是校验归一后的申请（handler 只读，用于组织响应与 payload）。
type Application struct {
	ID        string
	Content   string
	UserAgent string
}

// UseCase 是邮件提交用例（组合根装配）。
type UseCase struct {
	notices   NoticeWriter
	recipient string
	newID     func() string
	clock     port.Clock
}

// New 构造。recipient 为空时 Submit 返回 ErrNotConfigured。
func New(notices NoticeWriter, recipient string, newID func() string, clock port.Clock) *UseCase {
	if newID == nil {
		newID = func() string { return "ea-" + model.NewChallengeToken() }
	}
	return &UseCase{
		notices:   notices,
		recipient: strings.ToLower(strings.TrimSpace(recipient)),
		newID:     newID,
		clock:     clock,
	}
}

// Submit 校验、归一后入队，返回申请编号（用户可凭它回信引用）。
func (uc *UseCase) Submit(ctx context.Context, in Input) (string, error) {
	if uc.notices == nil || uc.recipient == "" {
		return "", ErrNotConfigured
	}
	content := strings.TrimSpace(in.Content)
	if content == "" {
		return "", ErrContentEmpty
	}
	if utf8.RuneCountInString(content) > maxContentRunes {
		return "", ErrContentTooLong
	}
	a := Application{
		ID:        uc.newID(),
		Content:   content,
		UserAgent: clampRunes(strings.TrimSpace(in.UserAgent), maxUserAgentRunes),
	}
	payload, err := json.Marshal(map[string]any{
		"application_id": a.ID,
		"content":        a.Content,
		"user_agent":     a.UserAgent,
		"created_at":     uc.now(),
	})
	if err != nil {
		return "", fmt.Errorf("emailapply: marshal payload: %w", err)
	}
	// Channel = email：不写站内提示，申请没有「本站读者需要看到的东西」。
	if err := uc.notices.Notify(ctx, model.OutboxKindEmailApply, a.ID,
		"email:"+uc.recipient, string(payload), model.OutboxChannelEmail); err != nil {
		return "", fmt.Errorf("emailapply: enqueue: %w", err)
	}
	return a.ID, nil
}

func (uc *UseCase) now() int64 {
	if uc.clock == nil {
		return time.Now().Unix()
	}
	return uc.clock.Now().Unix()
}

func clampRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}
