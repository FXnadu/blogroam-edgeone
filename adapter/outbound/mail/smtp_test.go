package mail

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"blogroam/core/model"
)

type fakeResolver struct {
	email string
	found bool
	err   error
}

func (f fakeResolver) EmailOf(_ context.Context, _ string) (string, bool, error) {
	return f.email, f.found, f.err
}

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
		Username: "u", Password: "p", MagicLinkTTL: 15 * time.Minute})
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
		name       string
		kind       model.OutboxKind
		payload    string
		wantSubj   string
		wantBody   []string
		wantErr    bool
	}{
		{
			name:     "magic_link 登录凭证（只含 code，v0.5）",
			kind:     model.OutboxKindMagicLink,
			payload:  `{"code":"918871","redirect_to":"/"}`,
			wantSubj: "博客漫游 · 登录验证码（15 分钟内有效）",
			wantBody: []string{"登录验证码：918871", "只能使用一次", "忽略这封邮件"},
		},
		{
			name:     "magic_link 绑定凭证（只含 link，v0.5）",
			kind:     model.OutboxKindMagicLink,
			payload:  `{"link":"https://example.com/verify?token=x","redirect_to":"/account/bind/email/u1"}`,
			wantSubj: "博客漫游 · 确认绑定邮箱（15 分钟内有效）",
			wantBody: []string{"https://example.com/verify?token=x", "绑定为第二种登录方式", "只能使用一次", "忽略这封邮件"},
		},
		{
			name:    "magic_link 缺 link 与 code",
			kind:    model.OutboxKindMagicLink,
			payload: `{"redirect_to":"/"}`,
			wantErr: true,
		},
		{
			name:    "坏 JSON",
			kind:    model.OutboxKindMagicLink,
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
			payload:  `{"feedback_id":"01FB1","category":"bug","category_label":"功能异常","content":"点关注没反应","contact":"A@B.com","page_url":"https://x.io/following","user_agent":"Go-http-client/1.1","created_at":1763300000}`,
			wantSubj: "博客漫游 · 问题反馈 · 功能异常 #01FB1",
			wantBody: []string{"编号：01FB1", "类别：功能异常", "点关注没反应", "A@B.com", "https://x.io/following", "Go-http-client/1.1"},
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
	n := &SmtpNotifier{ttl: 15 * time.Minute, resolver: fakeResolver{
		email: "owner@example.com", found: true}}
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
	if to, err := n.address(ctx, &model.OutboxMessage{Recipient: "user:u1"}); err != nil || to != "owner@example.com" {
		t.Errorf("user: 前缀应经 resolver 解析，得到 to=%q err=%v", to, err)
	}
	noEmail := &SmtpNotifier{resolver: fakeResolver{found: false}}
	if _, err := noEmail.address(ctx, &model.OutboxMessage{Recipient: "user:u2"}); !errors.Is(err, ErrSkipNoEmail) {
		t.Errorf("未绑定邮箱应返回 ErrSkipNoEmail，得到 %v", err)
	}
	noResolver := &SmtpNotifier{}
	if _, err := noResolver.address(ctx, &model.OutboxMessage{Recipient: "user:u3"}); !errors.Is(err, ErrSkipNoEmail) {
		t.Errorf("未装配 resolver 应返回 ErrSkipNoEmail，得到 %v", err)
	}
	broken := &SmtpNotifier{resolver: fakeResolver{err: errors.New("db down")}}
	if _, err := broken.address(ctx, &model.OutboxMessage{Recipient: "user:u4"}); err == nil || errors.Is(err, ErrSkipNoEmail) {
		t.Errorf("resolver 故障应返回真实错误供 worker 重试，得到 %v", err)
	}
}

// 无邮箱收件人：Send 必须在触碰 SMTP client 之前返回 nil（站内提示照常）。
func TestSmtpSendSkipsWhenNoEmail(t *testing.T) {
	n := &SmtpNotifier{ // client 刻意为 nil：一旦走到发送即 panic，测试即失败
		ttl:      15 * time.Minute,
		resolver: fakeResolver{found: false},
	}
	err := n.Send(context.Background(), &model.OutboxMessage{
		ID: "o1", Kind: model.OutboxKindClaimResult,
		Recipient: "user:u1", Payload: `{"claim_id":"c1","approve":true}`,
	})
	if err != nil {
		t.Fatalf("无邮箱收件人应跳过（nil），得到 %v", err)
	}
}
