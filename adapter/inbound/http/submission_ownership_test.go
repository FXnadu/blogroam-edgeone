package httpapi

// 入驻归属验证的端点级验证（F-06 v0.5 / T-4.1）：真实 SQLite + 真实用例，
// 外呼用 fake。覆盖 401/403、凭证只对本人可见、服务端判定不放行客户端声明、
// 未验归属不能通过审核（E-06-13）、跨域拒绝（E-06-12）、抓取失败可重试（E-06-14）、
// 改 URL 作废旧验证。

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"blogroam/core/model"
	"blogroam/core/port"
)

// createSubmission 用当下 checker 的规范化结果提交一条申请，返回 id 与状态。
func createSubmission(t *testing.T, env *testEnv, caller *model.Principal, site, feed string) (string, string) {
	t.Helper()
	rec := doReq(env.handler, http.MethodPost, "/api/v1/submissions",
		`{"blog_name":"归属测试","site_url":"`+site+`","feed_url":"`+feed+`"}`, caller)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create submission = %d / %s", rec.Code, rec.Body.String())
	}
	var body struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	_ = json.NewDecoder(rec.Body).Decode(&body)
	if body.ID == "" {
		t.Fatal("create 响应缺 id")
	}
	return body.ID, body.Status
}

// normalizedTo 把 fake 检查器的规范化结果指向本用例专用 feed，避开 C-11 撞车。
func normalizedTo(env *testEnv, feed string) {
	env.checker.res = port.FeedCheckResult{
		SiteReachable: true, FeedParseable: true, ArticleCount: 3, NormalizedFeed: feed,
	}
}

func TestSubmissionOwnershipEndpoints(t *testing.T) {
	env := newTestEnv(t)
	p := who("u1", "blogger")
	admin := who("admin1", "admin")
	const feed = "https://own.invalid/feed.xml"
	normalizedTo(env, feed)

	// 未登录：两个端点都要 401，不给任何凭证信息。
	for _, path := range []string{"/ownership", "/ownership/verify"} {
		rec := doReq(env.handler, http.MethodPost, "/api/v1/submissions/s-any"+path, `{}`, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("未登录 %s = %d, want 401", path, rec.Code)
		}
	}

	id, status := createSubmission(t, env, p, "https://own.invalid/", feed)
	if status != "pending_ownership" {
		t.Fatalf("自动检查通过后 status = %s, want pending_ownership", status)
	}

	// 非法方式 → E-06-01，不签发凭证。
	rec := doReq(env.handler, http.MethodPost, "/api/v1/submissions/"+id+"/ownership",
		`{"method":"dns_record"}`, p)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "E-06-01" {
		t.Fatalf("非法验证方式 = %d / %s", rec.Code, rec.Body.String())
	}

	// 还没签发就来校验 → E-06-06（不接受「没有凭证也算通过」）。
	rec = doReq(env.handler, http.MethodPost, "/api/v1/submissions/"+id+"/ownership/verify", `{}`, p)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "E-06-06" {
		t.Fatalf("未签发即校验 = %d / %s", rec.Code, rec.Body.String())
	}

	// 发起验证 → 200 + challenge。
	rec = doReq(env.handler, http.MethodPost, "/api/v1/submissions/"+id+"/ownership",
		`{"method":"rss_challenge"}`, p)
	if rec.Code != http.StatusOK {
		t.Fatalf("issue ownership = %d / %s", rec.Code, rec.Body.String())
	}
	var issued map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&issued)
	token, _ := issued["challenge"].(string)
	if token == "" || issued["status"] != "pending_ownership" || issued["ownership_method"] != "rss_challenge" {
		t.Fatalf("签发响应不完整: %v", issued)
	}
	// 同方式重复发起幂等：刷新页面不换码。
	rec = doReq(env.handler, http.MethodPost, "/api/v1/submissions/"+id+"/ownership",
		`{"method":"rss_challenge"}`, p)
	var again map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&again)
	if again["challenge"] != token {
		t.Fatalf("同方式重复发起换了凭证: %v vs %v", again["challenge"], token)
	}

	// 凭证仅本人可见：管理员看详情 / 看队列都拿不到 challenge。
	rec = doReq(env.handler, http.MethodGet, "/api/v1/submissions/"+id, "", p)
	if rec.Code != http.StatusOK {
		t.Fatalf("本人查看详情 = %d", rec.Code)
	}
	var mine map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&mine)
	if mine["challenge"] != token {
		t.Fatalf("本人详情应带 challenge: %v", mine["challenge"])
	}
	rec = doReq(env.handler, http.MethodGet, "/api/v1/submissions/"+id, "", admin)
	var asAdmin map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&asAdmin)
	if _, leaked := asAdmin["challenge"]; leaked {
		t.Fatalf("管理员详情不得下发 challenge（C-10 / X-04 S-02）: %v", asAdmin)
	}

	// 别人的申请：既不能发起也不能校验。
	rec = doReq(env.handler, http.MethodPost, "/api/v1/submissions/"+id+"/ownership/verify",
		`{}`, who("u2", "blogger"))
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "E-06-04" {
		t.Fatalf("越权校验 = %d / %s", rec.Code, rec.Body.String())
	}

	// 服务端抓取未命中 → 不放行，状态保持待验证。
	env.verifier.hit = false
	rec = doReq(env.handler, http.MethodPost, "/api/v1/submissions/"+id+"/ownership/verify",
		`{"verified":true}`, p) // 请求里的自述一律不消费
	if rec.Code != http.StatusOK {
		t.Fatalf("未命中校验 = %d / %s", rec.Code, rec.Body.String())
	}
	var miss map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&miss)
	if miss["verified"] != false || miss["status"] != "pending_ownership" {
		t.Fatalf("未命中却放行了: %v", miss)
	}
	if v, ok := miss["ownership_verified_at"].(string); ok && v != "" {
		t.Fatalf("未命中不应有验证时间: %v", miss)
	}

	// 抓取失败 → E-06-14，与「未命中」区分，前端可提示稍后重试。
	env.verifier.err = errors.New("dial timeout")
	rec = doReq(env.handler, http.MethodPost, "/api/v1/submissions/"+id+"/ownership/verify", `{}`, p)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "E-06-14" {
		t.Fatalf("抓取失败 = %d / %s", rec.Code, rec.Body.String())
	}
	env.verifier.err = nil

	// 命中 → 入人工队列，并带上验证时间。
	env.verifier.hit = true
	rec = doReq(env.handler, http.MethodPost, "/api/v1/submissions/"+id+"/ownership/verify", `{}`, p)
	if rec.Code != http.StatusOK {
		t.Fatalf("命中校验 = %d / %s", rec.Code, rec.Body.String())
	}
	var hit map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&hit)
	if hit["verified"] != true || hit["status"] != "pending_review" {
		t.Fatalf("命中后应入队: %v", hit)
	}
	if at, _ := hit["ownership_verified_at"].(string); at == "" {
		t.Fatalf("命中后缺 ownership_verified_at: %v", hit)
	}

	// 已入队不能再校验（幂等护栏）。
	rec = doReq(env.handler, http.MethodPost, "/api/v1/submissions/"+id+"/ownership/verify", `{}`, p)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "E-06-06" {
		t.Fatalf("入队后重复校验 = %d / %s", rec.Code, rec.Body.String())
	}

	// 队列里出现，且仍不下发凭证。
	rec = doReq(env.handler, http.MethodGet, "/api/v1/admin/queues?type=submission", "", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("管理员队列 = %d", rec.Code)
	}
	var page struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.NewDecoder(rec.Body).Decode(&page)
	var found map[string]any
	for _, item := range page.Items {
		if item["id"] == id {
			found = item
		}
	}
	if found == nil {
		t.Fatalf("已验归属的申请应进队列: %+v", page.Items)
	}
	if _, leaked := found["challenge"]; leaked {
		t.Fatalf("队列不得下发 challenge: %v", found)
	}
	if found["ownership_method"] != "rss_challenge" || found["ownership_verified_at"] == "" {
		t.Fatalf("队列缺归属验证留痕: %v", found)
	}

	// 通过审核后，claims 复用申请人真实放置的凭证（F-05 复查据此比对）。
	rec = doReq(env.handler, http.MethodPost, "/api/v1/admin/submissions/"+id+"/decide",
		`{"approve":true}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve = %d / %s", rec.Code, rec.Body.String())
	}
	var method, challenge string
	if err := env.db.Read().QueryRow(`
SELECT c.method, c.challenge FROM claims c
JOIN blogs b ON b.id = c.blog_id
WHERE b.feed_url = ? AND c.status = 'claimed'`, feed).Scan(&method, &challenge); err != nil {
		t.Fatal(err)
	}
	if method != "rss_challenge" || challenge != token {
		t.Fatalf("claims 凭证 = %s/%q, want rss_challenge/%q", method, challenge, token)
	}
}

// 未验归属的申请不在队列里，管理员直接命中 ID 也不能跳过验证收录博客。
func TestSubmissionApproveBlockedUntilOwnershipVerified(t *testing.T) {
	env := newTestEnv(t)
	p := who("u1", "blogger")
	admin := who("admin1", "admin")
	const feed = "https://blocked.invalid/feed.xml"
	normalizedTo(env, feed)

	id, _ := createSubmission(t, env, p, "https://blocked.invalid/", feed)

	rec := doReq(env.handler, http.MethodGet, "/api/v1/admin/queues?type=submission", "", admin)
	var page struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.NewDecoder(rec.Body).Decode(&page)
	for _, item := range page.Items {
		if item["id"] == id {
			t.Fatal("待验证归属的申请不得出现在人工队列")
		}
	}

	rec = doReq(env.handler, http.MethodPost, "/api/v1/admin/submissions/"+id+"/decide",
		`{"approve":true}`, admin)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "E-06-13" {
		t.Fatalf("未验归属即通过 = %d / %s, want 409 E-06-13", rec.Code, rec.Body.String())
	}
	// 拒绝不需要先验归属：垃圾申请可以直接驳回。
	rec = doReq(env.handler, http.MethodPost, "/api/v1/admin/submissions/"+id+"/decide",
		`{"approve":false,"reason":"资料不全"}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("未验归属直接拒绝 = %d / %s", rec.Code, rec.Body.String())
	}
}

// 站点与 Feed 不同主域名 → 当场拒绝（E-06-12），不给「挂知名站名指向自己 feed」留口子。
func TestSubmissionRejectsCrossDomainFeed(t *testing.T) {
	env := newTestEnv(t)
	p := who("u1", "blogger")

	rec := doReq(env.handler, http.MethodPost, "/api/v1/submissions",
		`{"blog_name":"跨域","site_url":"https://famous.example.com/","feed_url":"https://attacker.other.com/feed.xml"}`, p)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "E-06-12" {
		t.Fatalf("跨域提交 = %d / %s, want 400 E-06-12", rec.Code, rec.Body.String())
	}
	// 子域指向主域视为同域。
	normalizedTo(env, "https://blog.sub.invalid/feed.xml")
	if _, status := createSubmission(t, env, p, "https://blog.sub.invalid/", "https://blog.sub.invalid/feed.xml"); status != "pending_ownership" {
		t.Fatalf("同域子站提交 status = %s", status)
	}
	rec = doReq(env.handler, http.MethodPost, "/api/v1/submissions",
		`{"blog_name":"仿冒前缀","site_url":"https://famous.example.com/","feed_url":"https://famous.example.com.attacker.other/feed.xml"}`, p)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "E-06-12" {
		t.Fatalf("后缀仿冒 = %d / %s, want 400 E-06-12", rec.Code, rec.Body.String())
	}
}

// 改过站点 / Feed 就等于换了待证对象：既有验证结果作废，必须重新发起。
func TestSubmissionOwnershipInvalidatedByURLEdit(t *testing.T) {
	env := newTestEnv(t)
	p := who("u1", "blogger")
	const feed = "https://edit.invalid/feed.xml"
	normalizedTo(env, feed)

	id, _ := createSubmission(t, env, p, "https://edit.invalid/", feed)
	rec := doReq(env.handler, http.MethodPost, "/api/v1/submissions/"+id+"/ownership",
		`{"method":"rss_challenge"}`, p)
	var issued map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&issued)
	if issued["challenge"] == "" {
		t.Fatalf("签发失败: %v", issued)
	}
	env.verifier.hit = true
	if rec = doReq(env.handler, http.MethodPost, "/api/v1/submissions/"+id+"/ownership/verify", `{}`, p); rec.Code != http.StatusOK {
		t.Fatalf("首次校验 = %d / %s", rec.Code, rec.Body.String())
	}

	// 入队后改 Feed：PATCH 只放行 draft / pending_ownership / rejected，
	// 因此这里先把状态退回待验证（重提）再改地址。
	rec = doReq(env.handler, http.MethodPatch, "/api/v1/submissions/"+id,
		`{"feed_url":"https://edit.invalid/atom.xml"}`, p)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "E-06-06" {
		t.Fatalf("已入队申请不得再改: %d / %s", rec.Code, rec.Body.String())
	}

	// 另一条仍在待验证的申请：改 URL 后凭证立即作废，旧的放置位置不再算数。
	const feed2 = "https://edit2.invalid/feed.xml"
	normalizedTo(env, feed2)
	id2, status := createSubmission(t, env, p, "https://edit2.invalid/", feed2)
	if status != "pending_ownership" {
		t.Fatalf("第二条申请 status = %s", status)
	}
	rec = doReq(env.handler, http.MethodPost, "/api/v1/submissions/"+id2+"/ownership",
		`{"method":"meta_tag"}`, p)
	_ = json.NewDecoder(rec.Body).Decode(&issued)
	if issued["challenge"] == "" {
		t.Fatalf("第二条签发失败: %v", issued)
	}
	rec = doReq(env.handler, http.MethodPatch, "/api/v1/submissions/"+id2,
		`{"feed_url":"https://edit2.invalid/atom.xml"}`, p)
	if rec.Code != http.StatusOK {
		t.Fatalf("待验证归属时可改地址 = %d / %s", rec.Code, rec.Body.String())
	}
	var patched map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&patched)
	if c, ok := patched["challenge"].(string); ok && c != "" {
		t.Fatalf("改 Feed 后旧凭证应作废: %v", patched)
	}
	// 凭证已清空，直接校验按「还没发起」处理，不能拿旧位置的命中放行。
	rec = doReq(env.handler, http.MethodPost, "/api/v1/submissions/"+id2+"/ownership/verify", `{}`, p)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "E-06-06" {
		t.Fatalf("作废后校验 = %d / %s, want 409 E-06-06", rec.Code, rec.Body.String())
	}
}
