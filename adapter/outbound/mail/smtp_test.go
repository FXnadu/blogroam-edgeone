package mail

import (
	"context"
	"strings"
	"testing"
	"time"

	"blogroam/core/model"
)

func TestNewSmtpNotifierRequiresCredentials(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts SmtpOptions
	}{
		{"缺 host", SmtpOptions{Username: "u", Password: "p"}},
		{"缺 username", SmtpOptions{Host: "h", Password: "p"}},
		{"缺 password", SmtpOptions{Host: "h", Username: "u"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewSmtpNotifier(tc.opts); err == nil {
				t.Fatalf("期望凭据不全时报错，得到 nil")
			}
		})
	}
	// 只做配置不拨号，可安全构造。
	n, err := NewSmtpNotifier(SmtpOptions{Host: "smtp.example.com",
		Username: "u", Password: "p", EmailTokenTTL: 15 * time.Minute})
	if err != nil {
		t.Fatalf("凭据齐备应构造成功: %v", err)
	}
	if n.from != "u" {
		t.Fatalf("From 为空应回落 Username，得到 %q", n.from)
	}
}

func TestRenderMessage(t *testing.T) {
	ttl := 15 * time.Minute
	for _, tc := range []struct {
		name     string
		kind     model.OutboxKind
		payload  string
		wantSubj string
		wantBody []string
		wantErr  bool
	}{
		{
			name:     "email_verify 邮箱验证链接",
			kind:     model.OutboxKindEmailVerify,
			payload:  `{"link":"https://example.com/api/v1/edit/tok","purpose":"verify_email","redirect_to":"/"}`,
			wantSubj: "博客漫游 · 邮箱验证链接（15 分钟内有效）",
			wantBody: []string{"https://example.com/api/v1/edit/tok", "只能使用一次", "忽略这封邮件"},
		},
		{
			name:     "edit_link 博客编辑链接",
			kind:     model.OutboxKindEditLink,
			payload:  `{"link":"https://example.com/api/v1/edit/tok","purpose":"edit_blog","redirect_to":"/"}`,
			wantSubj: "博客漫游 · 博客编辑链接（15 分钟内有效）",
			wantBody: []string{"https://example.com/api/v1/edit/tok", "只能操作链接绑定的那一个博客", "忽略这封邮件"},
		},
		{
			name:    "email_verify 缺 link",
			kind:    model.OutboxKindEmailVerify,
			payload: `{"purpose":"verify_email"}`,
			wantErr: true,
		},
		{
			name:    "坏 JSON",
			kind:    model.OutboxKindEmailVerify,
			payload: `{not-json`,
			wantErr: true,
		},
		{
			name:     "claim_result 通过",
			kind:     model.OutboxKindClaimResult,
			payload:  `{"claim_id":"c1","approve":true,"reason":""}`,
			wantSubj: "博客漫游 · 博客认领审核结果",
			wantBody: []string{"已通过", "申请编号：c1"},
		},
		{
			name:     "claim_result 拒绝带原因",
			kind:     model.OutboxKindClaimResult,
			payload:  `{"claim_id":"c2","approve":false,"reason":"验证码不匹配"}`,
			wantBody: []string{"未通过", "原因：验证码不匹配"},
		},
		{
			name:     "submission_result",
			kind:     model.OutboxKindSubmissionResult,
			payload:  `{"submission_id":"s1","blog_name":"示例博客","approve":true}`,
			wantSubj: "博客漫游 · 博客入驻审核结果",
			wantBody: []string{"已通过", "博客：示例博客"},
		},
		{
			name:     "source_unhealthy",
			kind:     model.OutboxKindSourceUnhealthy,
			payload:  `{"source_id":"so1","blog_name":"示例博客","feed_url":"https://x.io/feed","reason":"连续 5 次超时"}`,
			wantSubj: "博客漫游 · 你的博客源抓取异常",
			wantBody: []string{"示例博客", "https://x.io/feed", "连续 5 次超时"},
		},
		{
			name:     "source_recovered",
			kind:     model.OutboxKindSourceRecovered,
			payload:  `{"source_id":"so1","blog_name":"示例博客","feed_url":"https://x.io/feed"}`,
			wantSubj: "博客漫游 · 你的博客源已恢复",
			wantBody: []string{"已恢复抓取", "https://x.io/feed"},
		},
		{
			name:     "bug_report（F-15：访客 → 站方邮箱，正文含用户原文）",
			kind:     model.OutboxKindBugReport,
			payload:  `{"feedback_id":"01FB1","category":"bug","category_label":"功能异常","content":"点关注没反应","contact":"A@B.com","page_url":"https://x.io/blogs","user_agent":"Go-http-client/1.1","created_at":1763300000}`,
			wantSubj: "博客漫游 · 问题反馈 · 功能异常 #01FB1",
			wantBody: []string{"编号：01FB1", "类别：功能异常", "点关注没反应", "A@B.com", "https://x.io/blogs", "Go-http-client/1.1"},
		},
		{
			name:     "bug_report 选填项留空走占位文案",
			kind:     model.OutboxKindBugReport,
			payload:  `{"feedback_id":"01FB2","category_label":"其他","content":"随便说说","created_at":0}`,
			wantBody: []string{"未留（匿名反馈）", "未填", "提交时间：未知"},
		},
		{
			name:    "未知 kind",
			kind:    model.OutboxKind("future_kind"),
			payload: `{}`,
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subj, body, err := renderMessage(&model.OutboxMessage{
				Kind: tc.kind, Payload: tc.payload}, ttl)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("期望报错，得到 subject=%q", subj)
				}
				return
			}
			if err != nil {
				t.Fatalf("意外错误: %v", err)
			}
			if tc.wantSubj != "" && subj != tc.wantSubj {
				t.Errorf("subject = %q, want %q", subj, tc.wantSubj)
			}
			for _, want := range tc.wantBody {
				if !strings.Contains(body, want) {
					t.Errorf("body 缺少 %q；body=%q", want, body)
				}
			}
		})
	}
}

func TestSmtpAddress(t *testing.T) {
	n := &SmtpNotifier{ttl: 15 * time.Minute}
	ctx := context.Background()

	if to, err := n.address(ctx, &model.OutboxMessage{Recipient: "email:a@b.c"}); err != nil || to != "a@b.c" {
		t.Errorf("email: 前缀应直取地址，得到 to=%q err=%v", to, err)
	}
	if _, err := n.address(ctx, &model.OutboxMessage{Recipient: "email:no-at"}); err == nil {
		t.Error("email: 缺 @ 应报错")
	}
	if _, err := n.address(ctx, &model.OutboxMessage{Recipient: "carrier:pigeon"}); err == nil {
		t.Error("未知前缀应报错")
	}
	if _, err := n.address(ctx, &model.OutboxMessage{Recipient: "user:u1"}); err == nil {
		t.Error("v0.3 已无 user: 收件人，应报错")
	}
}

// 非法收件人：Send 必须在触碰 SMTP client 之前返回错误（client 为 nil，否则 panic）。
func TestSmtpSendRejectsUnsupportedRecipient(t *testing.T) {
	n := &SmtpNotifier{ttl: 15 * time.Minute}
	err := n.Send(context.Background(), &model.OutboxMessage{
		ID: "o1", Kind: model.OutboxKindClaimResult,
		Recipient: "user:u1", Payload: `{"claim_id":"c1","approve":true}`,
	})
	if err == nil {
		t.Fatal("user: 收件人应返回错误供 worker 留痕")
	}
}
