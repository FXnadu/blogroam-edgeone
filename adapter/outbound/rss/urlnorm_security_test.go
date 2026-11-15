package rss

// urlnorm_security_test.go 是 X-04 S-05 / S-01 的回归测试：
// 外部 feed 提供的 URL 会被前端拼进 href="..." / src="..."，因此入库前
// 必须拒绝未编码的引号等危险字符，以及内网 IP 字面量。

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	gofeed "github.com/mmcdole/gofeed"
)

func TestCheckedExternalURLRejectsHTMLInjection(t *testing.T) {
	g := NewGuard()
	bad := []string{
		`https://example.com/" onmouseover="alert(1)`,
		`https://example.com/?a=" onfocus="fetch('/api/v1/admin/stats')`,
		`https://example.com/' onmouseover='alert(1)`,
		"https://example.com/<script>alert(1)</script>",
		"https://example.com/a b",
		"javascript:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"/relative/path",
	}
	for _, raw := range bad {
		if _, err := checkedExternalURL(raw, g); err == nil {
			t.Errorf("checkedExternalURL(%q) 应拒绝", raw)
		}
		if err := validateItemURL(raw, g); err == nil {
			t.Errorf("validateItemURL(%q) 应拒绝", raw)
		}
	}

	// 合法 URL 必须原样返回（E-10-12：展示用源原样，不做归一化）。
	good := []string{
		"https://blog.example.com/posts/1?utm_source=rss&id=42",
		"http://93.184.216.34/index.html",
		"https://example.com/a%20b?q=%22quoted%22",
	}
	for _, raw := range good {
		got, err := checkedExternalURL(raw, g)
		if err != nil {
			t.Errorf("checkedExternalURL(%q) 不应报错: %v", raw, err)
			continue
		}
		if got != raw {
			t.Errorf("checkedExternalURL(%q) = %q，应原样返回", raw, got)
		}
	}
}

func TestCheckedExternalURLBlocksIntranetLiterals(t *testing.T) {
	g := NewGuard()
	for _, raw := range []string{
		"http://127.0.0.1/admin",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.5/a",
		"https://[::1]/a",
	} {
		_, err := checkedExternalURL(raw, g)
		if err == nil {
			t.Errorf("checkedExternalURL(%q) 应拒绝内网字面量", raw)
			continue
		}
		var blocked *BlockedError
		if !errors.As(err, &blocked) {
			t.Errorf("checkedExternalURL(%q) 应返回 BlockedError，得到 %T: %v", raw, err, err)
		}
	}
}

func TestFeedIconURLRejectsUnsafeTargets(t *testing.T) {
	g := NewGuard()
	for _, icon := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"javascript:alert(1)",
		`https://cdn.example.com/" onerror="alert(1)`,
	} {
		feed := &gofeed.Feed{
			Link:  "https://blog.example.com/",
			Image: &gofeed.Image{URL: icon},
		}
		if got := feedIconURL(feed, g); got != "" {
			t.Errorf("feedIconURL(%q) = %q，应丢弃", icon, got)
		}
	}
	feed := &gofeed.Feed{
		Link:  "https://blog.example.com/",
		Image: &gofeed.Image{URL: "https://cdn.example.com/icon.png"},
	}
	if got := feedIconURL(feed, g); got != "https://cdn.example.com/icon.png" {
		t.Errorf("合法图标应保留，得到 %q", got)
	}
}

func TestIconLinkRejectsUnsafeTargets(t *testing.T) {
	base, err := url.Parse("https://blog.example.com/")
	if err != nil {
		t.Fatal(err)
	}
	g := NewGuard()
	unsafeBody := []byte(`<html><head>
<link rel="icon" href="http://169.254.169.254/x.png">
<link rel="apple-touch-icon" href="javascript:alert(1)">
<link rel="icon" href="https://cdn.example.com/a b.png">
</head></html>`)
	if got := iconLink(base, unsafeBody, g); got != "" {
		t.Errorf("iconLink 应全部丢弃不安全图标，得到 %q", got)
	}
	safeBody := []byte(`<html><head><link rel="apple-touch-icon" href="/icon.png"></head></html>`)
	if got := iconLink(base, safeBody, g); got != "https://blog.example.com/icon.png" {
		t.Errorf("合法相对图标应解析为绝对地址，得到 %q", got)
	}
}

func TestParseDropsArticleWithInjectedURL(t *testing.T) {
	// 恶意 feed：一条带属性注入的 link，一条合法 link。
	const feedXML = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <title>安全回归</title><link>https://blog.example.com/</link><description>d</description>
  <item>
    <title>evil</title>
    <link>https://blog.example.com/" onmouseover="alert(1)</link>
    <guid>g-evil</guid><pubDate>Thu, 12 Nov 2026 10:00:00 +0800</pubDate>
  </item>
  <item>
    <title>good</title>
    <link>https://blog.example.com/posts/ok.html</link>
    <guid>g-good</guid><pubDate>Thu, 12 Nov 2026 10:00:00 +0800</pubDate>
  </item>
</channel></rss>`
	res, err := Parse([]byte(feedXML), testOptions())
	// 至少有一条合法条目，Parse 不应返回 ErrNoValidItems。
	if err != nil {
		t.Fatalf("含合法条目的 feed 不应整体失败: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].URL != "https://blog.example.com/posts/ok.html" {
		t.Errorf("合法条目应保留，得到 %+v", res.Items)
	}
	found := false
	for _, d := range res.Dropped {
		if d.Reason == DropInvalidURL {
			found = true
		}
		if strings.Contains(d.Reason, "intranet") {
			t.Errorf("引号注入应按 invalid_url 丢弃，得到 %q", d.Reason)
		}
	}
	if !found {
		t.Errorf("应有一条因 invalid_url 被丢弃，得到 %+v", res.Dropped)
	}
}
