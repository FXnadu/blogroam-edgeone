package rss

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// parse_test.go 覆盖 T-2.6：F-10 §4 映射表（UC-10-01）、全文型 feed
// （UC-10-05）、tag 原样去重（UC-10-06）、时间兜底（UC-10-03）、
// 展示 URL 原样（UC-10-08）、丢弃条目（E-10-02/03）。

func firstRunes(s string, n int) string {
	return truncateRunes(s, n)
}

func loadFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("读取 fixture %s 失败: %v", name, err)
	}
	return b
}

func testOptions() ParseOptions {
	return ParseOptions{
		SummaryMaxChars: DefaultSummaryMaxChars,
		Now:             testNow,
		FutureTolerance: DefaultFutureTolerance,
		Guard:           NewGuard(),
	}
}

func TestParseRSS(t *testing.T) {
	res, err := Parse(loadFixture(t, "rss.xml"), testOptions())
	if err != nil {
		t.Fatalf("RSS fixture 不应报错: %v", err)
	}
	if res.Feed.Format != "rss" {
		t.Errorf("format = %q, want rss", res.Feed.Format)
	}
	if res.Feed.Title != "测试博客 & 仓库" {
		t.Errorf("feed 标题实体解码失败: %q", res.Feed.Title)
	}
	if res.Feed.SiteURL != "https://blog.example.com/" {
		t.Errorf("feed 站点链接: %q", res.Feed.SiteURL)
	}
	if len(res.Articles) != 2 {
		t.Fatalf("应解析出 2 篇（无标题条目被丢弃），得到 %d", len(res.Articles))
	}
	if len(res.Dropped) != 1 || res.Dropped[0].Reason != DropNoTitle {
		t.Fatalf("应丢弃 1 条无标题条目，得到 %+v", res.Dropped)
	}

	a := res.Articles[0]
	if a.Title != "Go 并发与幂等 & 去重" {
		t.Errorf("标题（剥标签+解码+去空白）: %q", a.Title)
	}
	if a.Author != "张三" {
		t.Errorf("作者（dc:creator）: %q", a.Author)
	}
	if a.GUID != "urn:uuid:aaa-bbb-ccc" {
		t.Errorf("GUID: %q", a.GUID)
	}
	// UC-10-08：展示 URL 原样保留 utm，去重键剥离。
	if a.URL != "https://blog.example.com/posts/go-concurrency.html?utm_source=rss&utm_medium=feed&id=42" {
		t.Errorf("展示 URL 应原样: %q", a.URL)
	}
	if a.NormalizedURL != "https://blog.example.com/posts/go-concurrency.html?id=42" {
		t.Errorf("去重键应去追踪参数并排序: %q", a.NormalizedURL)
	}
	// 发布时间：pubDate 带时区（+0800）
	want := time.Date(2026, 11, 9, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	if !a.PublishedAt.Equal(want) || a.PublishedFrom != FallbackNone {
		t.Errorf("发布时间: %v（%q）", a.PublishedAt, a.PublishedFrom)
	}
	// UC-10-06：tag 原样、条目内去重（「 Go语言 」trim 后与「Go语言」重合）
	if len(a.Tags) != 2 || a.Tags[0] != "Go语言" || a.Tags[1] != "Go" {
		t.Errorf("tags: %v", a.Tags)
	}
	// UC-10-04：摘要纯文本 + 200 字截断
	if a.Summary == "" {
		t.Fatal("摘要不应为空")
	}
	if n := len([]rune(a.Summary)); n > 200 {
		t.Errorf("摘要应 ≤200 字，得到 %d", n)
	}
	for _, frag := range []string{"<p>", "<b>", "\n"} {
		if strings.Contains(a.Summary, frag) {
			t.Errorf("摘要不应含 %q: %q", frag, a.Summary)
		}
	}
	if !strings.Contains(a.Summary, "GUID 优先去重") {
		t.Errorf("摘要内容异常（截断点太早？）: %q", firstRunes(a.Summary, 30))
	}

	// E-10-06：全文型条目（只有 content:encoded）→ 摘要为空但入库
	full := res.Articles[1]
	if full.Title != "只有全文的条目" {
		t.Errorf("全文型条目标题: %q", full.Title)
	}
	if full.Summary != "" {
		t.Errorf("全文型 feed 摘要必须为空，得到 %q", firstRunes(full.Summary, 40))
	}
}

func TestParseAtom(t *testing.T) {
	res, err := Parse(loadFixture(t, "atom.xml"), testOptions())
	if err != nil {
		t.Fatalf("Atom fixture 不应报错: %v", err)
	}
	if res.Feed.Format != "atom" {
		t.Errorf("format = %q, want atom", res.Feed.Format)
	}
	if res.Feed.SiteURL != "https://atom.example.com/" || res.Feed.FeedURL != "https://atom.example.com/atom.xml" {
		t.Errorf("feed 链接: site=%q self=%q", res.Feed.SiteURL, res.Feed.FeedURL)
	}
	if len(res.Articles) != 4 {
		t.Fatalf("应解析出 4 篇（无链接条目被丢弃），得到 %d", len(res.Articles))
	}
	if len(res.Dropped) != 1 || res.Dropped[0].Reason != DropNoURL {
		t.Fatalf("应丢弃 1 条无链接条目（E-10-03 优先于 E-10-02），得到 %+v", res.Dropped)
	}

	a := res.Articles[0] // e1 正常条目
	if a.Title != "Atom 正常条目" {
		t.Errorf("标题: %q", a.Title)
	}
	if a.URL != "https://atom.example.com/2026/11/normal.html" {
		t.Errorf("URL（rel=alternate）: %q", a.URL)
	}
	if a.GUID != "tag:atom.example.com,2026:e1" {
		t.Errorf("GUID（<id>）: %q", a.GUID)
	}
	if a.Author != "条目作者甲" {
		t.Errorf("作者（<author><name>）: %q", a.Author)
	}
	// F-10 §4：Atom tag 取 @term（gofeed universal 偏好 label，此处遵循文档）
	if len(a.Tags) != 1 || a.Tags[0] != "tech" {
		t.Errorf("tags（category @term）: %v", a.Tags)
	}
	if a.Summary != "这是 Atom 的 summary 摘要。" {
		t.Errorf("摘要（<summary>）: %q", a.Summary)
	}
	if a.PublishedFrom != FallbackNone {
		t.Errorf("正常条目不应有兜底原因: %q", a.PublishedFrom)
	}

	// e3：content type=text 可作摘要
	if res.Articles[1].Summary != "content type=text 时可作摘要（F-10 §4）。" {
		t.Errorf("content type=text 摘要: %q", res.Articles[1].Summary)
	}
	// e4：content type=html 一律不取 → 空摘要
	if res.Articles[2].Summary != "" {
		t.Errorf("content type=html 不应入摘要: %q", res.Articles[2].Summary)
	}
	// e5：未来时间 → 回落 first_seen（UC-10-03）
	future := res.Articles[3]
	if future.PublishedFrom != FallbackFuture || !future.PublishedAt.Equal(testNow) {
		t.Errorf("未来时间兜底: %v（%q）", future.PublishedAt, future.PublishedFrom)
	}
}

func TestParseJSONFeed(t *testing.T) {
	res, err := Parse(loadFixture(t, "feed.json"), testOptions())
	if err != nil {
		t.Fatalf("JSON Feed fixture 不应报错: %v", err)
	}
	if res.Feed.Format != "json" {
		t.Errorf("format = %q, want json", res.Feed.Format)
	}
	if res.Feed.SiteURL != "https://json.example.com/" || res.Feed.FeedURL != "https://json.example.com/feed.json" {
		t.Errorf("feed 链接: %q / %q", res.Feed.SiteURL, res.Feed.FeedURL)
	}
	if len(res.Articles) != 4 {
		t.Fatalf("应解析出 4 篇（无 url 条目被丢弃），得到 %d", len(res.Articles))
	}
	if len(res.Dropped) != 1 || res.Dropped[0].Reason != DropNoURL {
		t.Fatalf("应丢弃 1 条无 url 条目，得到 %+v", res.Dropped)
	}

	a := res.Articles[0]
	if a.Title != "JSON 正常条目" {
		t.Errorf("标题: %q", a.Title)
	}
	if a.URL != "https://json.example.com/2026/11/1?utm_source=feed" {
		t.Errorf("展示 URL 原样: %q", a.URL)
	}
	if a.NormalizedURL != "https://json.example.com/2026/11/1" {
		t.Errorf("去重键: %q", a.NormalizedURL)
	}
	if a.GUID != "https://json.example.com/2026/11/1" {
		t.Errorf("GUID（id）: %q", a.GUID)
	}
	if a.Author != "条目作者乙" {
		t.Errorf("作者（authors[].name）: %q", a.Author)
	}
	if a.Summary != "JSON Feed 自带的 summary 摘要。" {
		t.Errorf("摘要（summary）: %q", a.Summary)
	}
	if len(a.Tags) != 2 || a.Tags[0] != "JSON" || a.Tags[1] != "Feed" {
		t.Errorf("tags（含重复去重）: %v", a.Tags)
	}
	want := time.Date(2026, 11, 8, 18, 0, 0, 0, time.FixedZone("CST", 8*3600))
	if !a.PublishedAt.Equal(want) {
		t.Errorf("发布时间（date_published）: %v", a.PublishedAt)
	}

	// i2：content_text 作摘要（F-10 §4）
	if res.Articles[1].Summary != "content_text 是纯文本摘要来源（F-10 §4）。" {
		t.Errorf("content_text 摘要: %q", res.Articles[1].Summary)
	}
	// i3：content_html 一律不取 → 空摘要
	if res.Articles[2].Summary != "" {
		t.Errorf("content_html 不应入摘要: %q", res.Articles[2].Summary)
	}
	// i5：url 缺失回退 external_url
	if res.Articles[3].URL != "https://elsewhere.example.com/5" {
		t.Errorf("external_url 回退: %q", res.Articles[3].URL)
	}
}

func TestParseBrokenAndEmpty(t *testing.T) {
	// E-10-01：破损 feed
	_, err := Parse(loadFixture(t, "broken.xml"), testOptions())
	if !errors.Is(err, ErrParseFeed) {
		t.Errorf("破损 feed 应报 ErrParseFeed，得到 %v", err)
	}
	// E-10-13：0 篇有效条目
	res, err := Parse(loadFixture(t, "empty.xml"), testOptions())
	if !errors.Is(err, ErrNoValidItems) {
		t.Errorf("空 feed 应报 ErrNoValidItems，得到 %v", err)
	}
	if res == nil || len(res.Articles) != 0 {
		t.Errorf("空 feed 仍应返回 0 篇的结果对象")
	}
}

func TestParseDropsIntranetArticleURL(t *testing.T) {
	// E-10-03：条目 URL 指向内网 → 丢弃该条（不影响其他条目）。
	rss := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>内网条目</title>
<item><title>好条目</title><link>https://ok.example.com/1</link><guid>ok-1</guid></item>
<item><title>坏条目</title><link>http://192.168.0.9/secret</link><guid>bad-2</guid></item>
</channel></rss>`
	res, err := Parse([]byte(rss), testOptions())
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(res.Articles) != 1 || res.Articles[0].GUID != "ok-1" {
		t.Fatalf("应只保留 1 篇，得到 %+v", res.Articles)
	}
	if len(res.Dropped) != 1 || res.Dropped[0].Reason != DropIntranetURL {
		t.Errorf("内网条目应按 intranet_url 丢弃，得到 %+v", res.Dropped)
	}
}
