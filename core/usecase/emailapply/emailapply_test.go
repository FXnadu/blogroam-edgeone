package emailapply

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"blogroam/core/model"
)

// 邮件提交入驻单测：自由文本原样入队、空/超长校验、未配置拒绝。
// 不启库、不发网络——NoticeWriter 用内存假实现。

type fakeClock struct{ t time.Time }

func (c fakeClock) Now() time.Time { return c.t }

type recorded struct {
	kind      model.OutboxKind
	refID     string
	recipient string
	payload   string
	channel   model.OutboxChannel
}

type fakeNotices struct {
	records []recorded
	err     error
}

func (f *fakeNotices) Notify(_ context.Context, kind model.OutboxKind, refID, recipient, payload string,
	channel model.OutboxChannel) error {
	if f.err != nil {
		return f.err
	}
	f.records = append(f.records, recorded{kind, refID, recipient, payload, channel})
	return nil
}

func newUC(n NoticeWriter, to string) *UseCase {
	return New(n, to, func() string { return "EA1" }, fakeClock{t: time.Unix(1763300000, 0)})
}

const sampleContent = "联系邮箱：Reader@Example.COM\n博客名称：某某的独立博客\n站点地址：https://reader.example/\nFeed 地址：https://reader.example/feed.xml\n简介：记录阅读与旅行"

func validInput() Input {
	return Input{Content: "  " + sampleContent + "  ", UserAgent: "Mozilla/5.0"}
}

func TestSubmitHappyPath(t *testing.T) {
	n := &fakeNotices{}
	uc := newUC(n, " Hello@BlogRoam.COM ")
	id, err := uc.Submit(context.Background(), validInput())
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if id != "EA1" {
		t.Fatalf("id = %q, want EA1", id)
	}
	if len(n.records) != 1 {
		t.Fatalf("入队 %d 条, want 1", len(n.records))
	}
	r := n.records[0]
	if r.kind != model.OutboxKindEmailApply {
		t.Fatalf("kind = %q, want email_apply", r.kind)
	}
	if r.refID != "EA1" {
		t.Fatalf("refID = %q, want EA1", r.refID)
	}
	if r.recipient != "email:hello@blogroam.com" {
		t.Fatalf("recipient = %q", r.recipient)
	}
	if r.channel != model.OutboxChannelEmail {
		t.Fatalf("channel = %q, want email", r.channel)
	}
	var p map[string]any
	if err := json.Unmarshal([]byte(r.payload), &p); err != nil {
		t.Fatalf("payload 非 JSON: %v", err)
	}
	// 原文只去首尾空白，内容不改写、不解析。
	if p["content"] != sampleContent {
		t.Fatalf("原文未原样入队: %v", p["content"])
	}
	if _, ok := p["email"]; ok {
		t.Fatal("自由文本不应被解析成 email 字段")
	}
	if p["created_at"] != float64(1763300000) {
		t.Fatalf("created_at = %v", p["created_at"])
	}
	if p["user_agent"] != "Mozilla/5.0" {
		t.Fatalf("user_agent = %v", p["user_agent"])
	}
}

func TestSubmitValidation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Input)
		want   error
	}{
		{"空内容", func(in *Input) { in.Content = "   " }, ErrContentEmpty},
		{"纯换行", func(in *Input) { in.Content = "\n\t\n" }, ErrContentEmpty},
		{"内容超长", func(in *Input) { in.Content = strings.Repeat("字", 8001) }, ErrContentTooLong},
		{"内容刚好到上限", func(in *Input) { in.Content = strings.Repeat("字", 8000) }, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := validInput()
			tc.mutate(&in)
			_, err := newUC(&fakeNotices{}, "hello@blogroam.com").Submit(context.Background(), in)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestSubmitNotConfigured(t *testing.T) {
	_, err := newUC(&fakeNotices{}, "  ").Submit(context.Background(), validInput())
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err = %v, want ErrNotConfigured", err)
	}
}

func TestSubmitEnqueueError(t *testing.T) {
	wantErr := errors.New("smtp down")
	uc := newUC(&fakeNotices{err: wantErr}, "hello@blogroam.com")
	_, err := uc.Submit(context.Background(), validInput())
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
}
