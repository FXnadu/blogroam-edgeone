package httpapi

// feedback_test.go 覆盖 F-15 / T-9.1 的入口层契约（X-01 v1.17 §2、F-15 §6/§8）：
// 匿名可提（无 401）、0020 后 bug_report 能落库、编号即 ref_id、
// 校验失败的 E-15-nn 映射、不写读者通知、骨架 Deps{} 仍 501。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"blogroam/core/model"
)

const validFeedbackBody = `{"category":"bug","content":"信息流第二页一直转圈，刷新后还是打不开。"}`

func outboxRows(t *testing.T, env *testEnv, kind string) []struct {
	refID     string
	recipient string
	channel   string
	payload   string
} {
	t.Helper()
	rows, err := env.db.Read().Query(
		`SELECT COALESCE(ref_id,''), recipient, channel, payload FROM notification_outbox WHERE kind = ?`,
		kind)
	if err != nil {
		t.Fatalf("查 outbox: %v", err)
	}
	defer rows.Close()
	var out []struct {
		refID     string
		recipient string
		channel   string
		payload   string
	}
	for rows.Next() {
		var rec struct {
			refID     string
			recipient string
			channel   string
			payload   string
		}
		if err := rows.Scan(&rec.refID, &rec.recipient, &rec.channel, &rec.payload); err != nil {
			t.Fatalf("scan outbox: %v", err)
		}
		out = append(out, rec)
	}
	return out
}

func TestFeedbackAnonymousAccepted(t *testing.T) {
	env := newTestEnv(t)
	// 匿名：不带 Principal，也不该收到 401（F-15 §3「读者无需账号」）。
	rec := doReq(env.handler, http.MethodPost, "/api/v1/feedback", validFeedbackBody, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("匿名提交 = %d, want 200（body %s）", rec.Code, rec.Body.String())
	}
	var body struct {
		Accepted   bool   `json:"accepted"`
		FeedbackID string `json:"feedback_id"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !body.Accepted || body.FeedbackID == "" {
		t.Fatalf("响应 = %+v, want accepted + 非空 feedback_id", body)
	}

	got := outboxRows(t, env, string(model.OutboxKindBugReport))
	if len(got) != 1 {
		t.Fatalf("bug_report 行数 = %d, want 1", len(got))
	}
	if got[0].recipient != "email:hello@blogroam.com" {
		t.Errorf("收件人 = %q", got[0].recipient)
	}
	// email 通道：notify.UseCase 不写站内提示，反馈不该混进读者的通知列表。
	if got[0].channel != "email" {
		t.Errorf("channel = %q, want email", got[0].channel)
	}
	if got[0].refID != body.FeedbackID {
		t.Errorf("ref_id = %q, want = feedback_id %q", got[0].refID, body.FeedbackID)
	}
	var n int
	if err := env.db.Read().QueryRow(`SELECT count(*) FROM notifications`).Scan(&n); err != nil {
		t.Fatalf("count notifications: %v", err)
	}
	if n != 1 { // newTestEnv 预置一条，未增加即为「不写站内提示」
		t.Fatalf("通知数 = %d, want 保持预置的 1", n)
	}
}

// 连续两条必须各自成行：ref_id 相同时 C-13 唯一索引 + ON CONFLICT DO NOTHING
// 会让第二条被静默丢掉，前端却已经回了「已收到」。
func TestFeedbackTwoReportsBothPersisted(t *testing.T) {
	env := newTestEnv(t)
	ids := map[string]bool{}
	for i := 0; i < 2; i++ {
		rec := doReq(env.handler, http.MethodPost, "/api/v1/feedback", validFeedbackBody, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("第 %d 条 = %d", i+1, rec.Code)
		}
		var body struct {
			FeedbackID string `json:"feedback_id"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if ids[body.FeedbackID] {
			t.Fatalf("第 %d 条编号重复：%q", i+1, body.FeedbackID)
		}
		ids[body.FeedbackID] = true
	}
	if got := outboxRows(t, env, string(model.OutboxKindBugReport)); len(got) != 2 {
		t.Fatalf("bug_report 行数 = %d, want 2", len(got))
	}
}

func TestFeedbackValidationCodes(t *testing.T) {
	env := newTestEnv(t)
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"缺类别", `{"content":"这是一条足够长的反馈内容"}`, "E-15-01"},
		{"类别非法", `{"category":"spam","content":"这是一条足够长的反馈内容"}`, "E-15-01"},
		{"正文过短", `{"category":"bug","content":"太短"}`, "E-15-02"},
		{"正文超长", `{"category":"bug","content":"` + strings.Repeat("字", 2001) + `"}`, "E-15-02"},
		{"正文含 NUL", `{"category":"bug","content":"这是一条足够长的反馈` + `\u0000` + `内容"}`, "E-15-02"},
		{"联系邮箱非法", `{"category":"bug","content":"这是一条足够长的反馈内容","contact":"nope"}`, "E-15-03"},
		{"页面地址超长", `{"category":"bug","content":"这是一条足够长的反馈内容","page_url":"` +
			strings.Repeat("u", 501) + `"}`, "E-15-04"},
		// 空 body / 坏 JSON 不单独报错形态：统一落到最基础的必填校验。
		{"空 body", ``, "E-15-01"},
		{"坏 JSON", `{not-json`, "E-15-01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doReq(env.handler, http.MethodPost, "/api/v1/feedback", tc.body, nil)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("= %d, want 400（body %s）", rec.Code, rec.Body.String())
			}
			if got := errCode(t, rec); got != tc.want {
				t.Fatalf("错误码 = %s, want %s", got, tc.want)
			}
		})
	}
	if got := outboxRows(t, env, string(model.OutboxKindBugReport)); len(got) != 0 {
		t.Fatalf("校验失败仍入队 %d 条", len(got))
	}
}

// 选填项留空 = 匿名反馈，不应被邮箱校验拦下。
func TestFeedbackContactOptional(t *testing.T) {
	env := newTestEnv(t)
	rec := doReq(env.handler, http.MethodPost, "/api/v1/feedback",
		`{"category":"other","content":"这是一条足够长的反馈内容","contact":"  "}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("留空联系邮箱应受理 = %d（body %s）", rec.Code, rec.Body.String())
	}
}

// UA 只从请求头取：请求体里自报 user_agent 不参与，正文里也不会被覆盖。
func TestFeedbackUserAgentFromHeaderOnly(t *testing.T) {
	env := newTestEnv(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/feedback",
		strings.NewReader(`{"category":"bug","content":"这是一条足够长的反馈内容","user_agent":"伪造的"}`))
	req.Header.Set("User-Agent", "RealBrowser/1.0")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("= %d, body %s", rec.Code, rec.Body.String())
	}
	got := outboxRows(t, env, string(model.OutboxKindBugReport))
	if len(got) != 1 {
		t.Fatalf("行数 = %d", len(got))
	}
	if !strings.Contains(got[0].payload, "RealBrowser/1.0") ||
		strings.Contains(got[0].payload, "伪造的") {
		t.Fatalf("payload 未只取请求头 UA: %s", got[0].payload)
	}
}

// 骨架口径不变：未装配 Feedback 时仍是 501 + E-90-01，且 taskHints 指到 T-9.1。
func TestFeedbackPlaceholderWhenNotWired(t *testing.T) {
	rec := doReq(New(Deps{}), http.MethodPost, "/api/v1/feedback", validFeedbackBody, nil)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("骨架 = %d, want 501", rec.Code)
	}
	// errCode 会读空 rec.Body，故一次性解析 code 与 details.task。
	var b errorBody
	if err := json.NewDecoder(rec.Body).Decode(&b); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if b.Error.Code != "E-90-01" {
		t.Fatalf("错误码 = %s, want E-90-01", b.Error.Code)
	}
	if b.Error.Details["task"] != "T-9.1" {
		t.Fatalf("task = %v, want T-9.1", b.Error.Details["task"])
	}
}
