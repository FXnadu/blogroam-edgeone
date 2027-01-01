// Package feedback 承载访客问题反馈（F-15 / T-9.x）。
//
// 关键领域决策：**不建 feedback 业务表**。一条反馈即一条 kind=bug_report 的
// notification_outbox 记录（0020），正文进 payload、由 serve 的发信 worker
// 投递到站方邮箱（FEEDBACK_TO_EMAIL），邮箱本身即归档。理由：
//   - 反馈的唯一消费者是人、通道是邮件，再建一张表要么与之双写不一致，
//     要么变成没人看的副本；
//   - outbox 已自带重试（E-11-02 终态行不丢）与幂等（C-13），复用即得到
//     「SMTP 抖动不丢反馈」，自建通路要再实现一遍；
//   - 将来若要后台列表，是新增一个读视图的问题，不是现在预建写表的问题。
//
// 与另外五种 kind 的方向相反：那些是「站方 → 用户」，本类型是「访客 → 站方」。
// 因此收件人是配置项而非用户身份，站内提示（notifications）一律不写。
//
// 本包只依赖 core/model 与 core/port；持久化与发信都不在本包。
package feedback

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"blogroam/core/model"
	"blogroam/core/port"
)

// 类别枚举（F-15 §4）。取值是对外契约的一部分，改值等于改契约。
const (
	CategoryBug     = "bug"     // 功能异常：报错、打不开、数据不对
	CategoryContent = "content" // 文章收录问题
	CategoryAccount = "account" // 邮箱令牌、认领、隐私与下架
	CategoryOther   = "other"   // 其他
)

// categoryLabels 决定邮件里的中文类别，顺序即前台单选按钮的顺序。
var categoryLabels = map[string]string{
	CategoryBug:     "功能异常",
	CategoryContent: "文章收录",
	CategoryAccount: "邮箱令牌与认领",
	CategoryOther:   "其他",
}

var (
	// ErrCategoryInvalid 表示类别不在枚举内（入口层映射 E-15-01 → 400）。
	ErrCategoryInvalid = errors.New("feedback: 反馈类别不合法")
	// ErrContentInvalid 表示正文为空、过短、超长或含控制字符（E-15-02 → 400）。
	ErrContentInvalid = errors.New("feedback: 反馈内容不合法")
	// ErrContactInvalid 表示选填联系邮箱格式不对或超长（E-15-03 → 400）。
	ErrContactInvalid = errors.New("feedback: 联系邮箱不合法")
	// ErrPageURLInvalid 表示选填页面地址超长（E-15-04 → 400）。
	ErrPageURLInvalid = errors.New("feedback: 页面地址不合法")
	// ErrNotConfigured 表示站方收件邮箱未配置（E-15-05 → 503）。
	// 装配缺陷而非用户过错：不静默丢弃，也不降级成「假装收到」。
	ErrNotConfigured = errors.New("feedback: 未配置反馈收件邮箱")
)

// 长度约束（X-01 §3；按**字符**计，中文一个算一个）。
const (
	minContentRunes = 10
	maxContentRunes = 2000
	maxContactBytes = 200
	maxPageURLRunes = 500
	maxUserAgentRunes = 200
)

// NoticeWriter 只写入队（notify.UseCase 结构性满足）。不叫 Notifier：
// port.Notifier 指发信传输，本接口只入队（与 claim / submission 同角色名）。
type NoticeWriter interface {
	Notify(ctx context.Context, kind model.OutboxKind, refID, recipient, payload string, channel model.OutboxChannel) error
}

// Input 是一条反馈的原始入参。UserAgent 由入口层从请求头带入，
// 不是客户端可自报字段——它只用于排障，不参与判定。
type Input struct {
	Category  string
	Content   string
	Contact   string // 选填：填了就校验，方便站方回信追问
	PageURL   string // 选填：出问题的页面
	UserAgent string
}

// Report 是校验并归一后的反馈（handler 只读，用于组织响应与 payload）。
type Report struct {
	ID        string
	Category  string
	Content   string
	Contact   string
	PageURL   string
	UserAgent string
}

// UseCase 是反馈用例（组合根装配）。
type UseCase struct {
	notices   NoticeWriter
	recipient string // 站方邮箱（FEEDBACK_TO_EMAIL，小写）
	newID     func() string
	clock     port.Clock
}

// New 构造。recipient 为空时 Submit 返回 ErrNotConfigured（装配期不报错，
// 免得单测与 crawl 场景被拖住）；newID 为 nil 时回落到时间戳 + 随机段。
func New(notices NoticeWriter, recipient string, newID func() string, clock port.Clock) *UseCase {
	if newID == nil {
		newID = func() string { return "fb-" + model.NewChallengeToken() }
	}
	return &UseCase{notices: notices, recipient: strings.ToLower(strings.TrimSpace(recipient)), newID: newID, clock: clock}
}

// Submit 校验、归一后入队，返回反馈编号（访客可凭它回信引用）。
//
// 编号同时是 outbox 的 ref_id：幂等键 (kind, ref_id, recipient) 里 ref_id 若
// 为空，第二条起会与第一条撞在 C-13 唯一索引上被静默丢弃（Enqueue 是
// ON CONFLICT DO NOTHING），所以每条反馈必须带自己的 ID。
func (uc *UseCase) Submit(ctx context.Context, in Input) (string, error) {
	if uc.notices == nil {
		return "", ErrNotConfigured
	}
	if uc.recipient == "" {
		return "", ErrNotConfigured
	}
	category := strings.TrimSpace(in.Category)
	label, ok := categoryLabels[category]
	if !ok {
		return "", ErrCategoryInvalid
	}
	content, err := normalizeContent(in.Content)
	if err != nil {
		return "", err
	}
	contact, err := normalizeContact(in.Contact)
	if err != nil {
		return "", err
	}
	pageURL, err := normalizePageURL(in.PageURL)
	if err != nil {
		return "", err
	}
	id := uc.newID()
	createdAt := uc.now()

	payload, err := json.Marshal(map[string]any{
		"feedback_id":    id,
		"category":       category,
		"category_label": label,
		"content":        content,
		"contact":        contact,
		"page_url":       pageURL,
		"user_agent":     clampRunes(strings.TrimSpace(in.UserAgent), maxUserAgentRunes),
		"created_at":     createdAt,
	})
	if err != nil {
		return "", fmt.Errorf("feedback: marshal payload: %w", err)
	}
	// Channel = email：notify.UseCase 对 email 通道不写站内提示，反馈没有
	// 「本站读者需要看到的东西」，也不该混进读者的通知列表。
	if err := uc.notices.Notify(ctx, model.OutboxKindBugReport, id, "email:"+uc.recipient,
		string(payload), model.OutboxChannelEmail); err != nil {
		return "", fmt.Errorf("feedback: enqueue: %w", err)
	}
	return id, nil
}

// now 返回 unix 秒；clock 未注入时回落系统时间（与入口层 Clock 同一口径）。
func (uc *UseCase) now() int64 {
	if uc.clock == nil {
		return time.Now().Unix()
	}
	return uc.clock.Now().Unix()
}

// normalizeContent 去首尾空白后按字符计长度，拒绝控制字符。
// 拒绝 \r 之外还顺带抹平「粘贴进来的 Windows 换行」，让邮件正文形态稳定；
// \n 与 \t 保留（分段与缩进是有效表达）。
func normalizeContent(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if n := utf8.RuneCountInString(s); n < minContentRunes || n > maxContentRunes {
		return "", ErrContentInvalid
	}
	for _, r := range s {
		if r == '\n' || r == '\t' {
			continue
		}
		if unicode.IsControl(r) {
			return "", ErrContentInvalid
		}
	}
	return s, nil
}

// normalizeContact 空 = 未填（允许匿名反馈），非空则走全站同一份邮箱口径。
func normalizeContact(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if len(s) > maxContactBytes || !model.ValidEmail(s) {
		return "", ErrContactInvalid
	}
	return strings.ToLower(s), nil
}

// normalizePageURL 只做长度收敛：正文里的地址是给人看的线索，本站不抓取，
// 因此不需要过 SSRF 白名单（那是「服务端会去请求」的入参才有的约束）。
func normalizePageURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if utf8.RuneCountInString(s) > maxPageURLRunes {
		return "", ErrPageURLInvalid
	}
	return s, nil
}

func clampRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max])
}
