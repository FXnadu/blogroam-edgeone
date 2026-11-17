package feedback

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"blogroam/core/model"
)

// F-15 / T-9.1 单测：类别与长度校验、编号即 ref_id、email 通道不写站内提示。
// 不启库、不发网络（结构 §10.2）。

type fakeClock struct{ t time.Time }

func (c fakeClock) Now() time.Time { return c.t }

type recordedNotice struct {
	kind      model.OutboxKind
	refID     string
	recipient string
	payload   string
	channel   model.OutboxChannel
}

type fakeNotices struct {
	records []recordedNotice
	err     error
}

func (f *fakeNotices) Notify(_ context.Context, kind model.OutboxKind, refID, recipient, payload string,
	channel model.OutboxChannel) error {
	if f.err != nil {
		return f.err
	}
	f.records = append(f.records, recordedNotice{kind, refID, recipient, payload, channel})
	return nil
}

func newUC(n NoticeWriter, to string) *UseCase {
	seq := 0
	return New(n, to, func() string {
		seq++
		return "FB" + string(rune('0'+seq))
	}, fakeClock{t: time.Unix(1763300000, 0)})
}

func TestSubmitHappyPath(t *testing.T) {
	n := &fakeNotices{}
	uc := newUC(n, "Hello@BlogRoam.COM ")

	id, err := uc.Submit(context.Background(), Input{
		Category:  " bug ",
		Content:  "  信息流第二页打不开，一直转圈。  ",
		Contact:  " Reader@Example.COM ",
		PageURL:  "https://blogroam.example/feed?cursor=abc",
		UserAgent: "Mozilla/5.0",
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if id != "FB1" {
		t.Fatalf("id = %q, want FB1", id)
	}
	if len(n.records) != 1 {
		t.Fatalf("入队 %d 条, want 1", len(n.records))
	}
	rec := n.records[0]
	// 方向反转（F-15 §5）：kind 是 bug_report、收件人是站方邮箱、通道只有 email。
	if rec.kind != model.OutboxKindBugReport {
		t.Errorf("kind = %q", rec.kind)
	}
	if rec.recipient != "email:hello@blogroam.com" {
		t.Errorf("recipient = %q, want 小写化的站方邮箱", rec.recipient)
	}
	if rec.channel != model.OutboxChannelEmail {
		t.Errorf("channel = %q, want email（反馈不进读者通知列表）", rec.channel)
	}
	// ref_id 必须是本条反馈自己的编号：撞 C-13 幂等键会让第二条起被静默丢弃。
	if rec.refID != id {
		t.Errorf("ref_id = %q, want = 反馈编号 %q", rec.refID, id)
	}

	var payload map[string]any
	if err := json.Unmarshal([]byte(rec.payload), &payload); err != nil {
		t.Fatalf("payload 非法 JSON: %v", err)
	}
	if got := payload["content"]; got != "信息流第二页打不开，一直转圈。" {
		t.Errorf("content 未去首尾空白: %q", got)
	}
	if got := payload["contact"]; got != "reader@example.com" {
		t.Errorf("contact = %q, want 小写", got)
	}
	if got := payload["category_label"]; got != "功能异常" {
		t.Errorf("category_label = %q", got)
	}
	if got := payload["created_at"]; got != float64(1763300000) {
		t.Errorf("created_at = %v", got)
	}
}

func TestSubmitValidation(t *testing.T) {
	n := &fakeNotices{}
	uc := newUC(n, "hello@blogroam.com")
	base := Input{Category: "bug", Content: "这是一条足够长的反馈内容"}

	for _, tc := range []struct {
		name string
		in   Input
		want error
	}{
		{"类别缺失", Input{Content: base.Content}, ErrCategoryInvalid},
		{"类别不在枚举", Input{Category: "spam", Content: base.Content}, ErrCategoryInvalid},
		{"正文空", Input{Category: "bug", Content: "   "}, ErrContentInvalid},
		{"正文过短", Input{Category: "bug", Content: "打不开"}, ErrContentInvalid},
		{"正文超长", Input{Category: "bug", Content: strings.Repeat("字", maxContentRunes+1)}, ErrContentInvalid},
		{"正文含控制字符", Input{Category: "bug", Content: "第一段\r\n第二段\t第三段\x00"}, ErrContentInvalid},
		{"联系邮箱非法", Input{Category: "bug", Content: base.Content, Contact: "not-an-email"}, ErrContactInvalid},
		{"联系邮箱超长", Input{Category: "bug", Content: base.Content, Contact: strings.Repeat("a", 210) + "@x.io"}, ErrContactInvalid},
		{"页面地址超长", Input{Category: "bug", Content: base.Content, PageURL: strings.Repeat("u", maxPageURLRunes+1)}, ErrPageURLInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(n.records)
			if _, err := uc.Submit(context.Background(), tc.in); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if len(n.records) != before {
				t.Fatal("校验失败不应入队")
			}
		})
	}

	// 边界内：正好 10 个字符、正文里的 \n 与 \t 是有效表达，不当控制字符拒掉。
	if _, err := uc.Submit(context.Background(), Input{
		Category: "other", Content: "一二三四五六七八九十",
	}); err != nil {
		t.Fatalf("10 字正文应通过: %v", err)
	}
	if _, err := uc.Submit(context.Background(), Input{
		Category: "bug", Content: "第一行\n\t缩进第二行\n第三行",
	}); err != nil {
		t.Fatalf("换行与制表符应保留: %v", err)
	}
}

func TestSubmitWithoutRecipientConfigured(t *testing.T) {
	n := &fakeNotices{}
	if _, err := New(n, "", nil, fakeClock{}).Submit(context.Background(),
		Input{Category: "bug", Content: "这是一条足够长的反馈内容"}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("未配置收件邮箱应 ErrNotConfigured，得到 %v", err)
	}
	if len(n.records) != 0 {
		t.Fatal("未配置时不应入队")
	}
}

// 两条不同反馈必须各自入队：Enqueue 是 ON CONFLICT DO NOTHING，ref_id 若相同
// 第二条会被静默丢掉，用户看到「已收到」但站方只有一封邮件。
func TestSubmitTwoReportsDoNotCollide(t *testing.T) {
	n := &fakeNotices{}
	uc := newUC(n, "hello@blogroam.com")
	for i := 0; i < 2; i++ {
		if _, err := uc.Submit(context.Background(),
			Input{Category: "bug", Content: "这是一条足够长的反馈内容"}); err != nil {
			t.Fatalf("submit %d: %v", i, err)
		}
	}
	if len(n.records) != 2 {
		t.Fatalf("入队 %d 条, want 2", len(n.records))
	}
	if n.records[0].refID == n.records[1].refID {
		t.Fatalf("两条反馈 ref_id 相同（%q），会撞 C-13 幂等键", n.records[0].refID)
	}
}

func TestSubmitEnqueueErrorPropagates(t *testing.T) {
	sentinel := errors.New("db down")
	uc := newUC(&fakeNotices{err: sentinel}, "hello@blogroam.com")
	if _, err := uc.Submit(context.Background(),
		Input{Category: "bug", Content: "这是一条足够长的反馈内容"}); err == nil {
		t.Fatal("入队失败必须上报，不能假装已收到")
	}
}
