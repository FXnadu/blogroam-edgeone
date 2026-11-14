package rss

import (
	"net/url"
	"testing"
)

// robots_test.go 覆盖 robots.txt REP 核心子集的解析与匹配（纯内存，无网络）。

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestParseRobots(t *testing.T) {
	body := `# 注释行
User-agent: *
Disallow: /private/

User-agent: blogroamcrawler
Disallow: /tmp
Disallow:
Allow: /tmp/open

User-agent: otherbot
Disallow: /
`
	e := parseRobots(body)
	if got := e.rulePaths("blogroamcrawler"); len(got) != 3 {
		t.Errorf("blogroamcrawler 组应有 3 条规则（含空 Disallow 标记组存在），得到 %v", got)
	}
	if got := e.rulePaths("*"); len(got) != 1 {
		t.Errorf("* 组应有 1 条规则，得到 %v", got)
	}
	if got := e.rulePaths("otherbot"); len(got) != 1 {
		t.Errorf("otherbot 组应有 1 条规则，得到 %v", got)
	}
}

func TestRobotsAllowed(t *testing.T) {
	rc := newRobotsCache()
	rc.store(mustURL(t, "https://example.com/feed.xml"), `User-agent: *
Disallow: /private/

User-agent: blogroamcrawler
Disallow: /tmp
Allow: /tmp/open
`)
	cases := []struct {
		name, ua, path string
		want           bool
	}{
		{"我们的 UA：未限制路径", "BlogRoamCrawler/0.1", "/feed.xml", true},
		{"我们的 UA：disallow", "BlogRoamCrawler/0.1", "/tmp/cache", false},
		{"我们的 UA：更长 allow 覆盖", "BlogRoamCrawler/0.1", "/tmp/open/1", true},
		{"我们的 UA 不受 * 组影响", "BlogRoamCrawler/0.1", "/private/x", true},
		{"未知 UA 走 * 组", "UnknownBot/2", "/private/x", false},
		{"未知 UA 的未限制路径", "UnknownBot/2", "/public", true},
	}
	for _, c := range cases {
		u := mustURL(t, "https://example.com"+c.path)
		if got := rc.allowed(c.ua, u); got != c.want {
			t.Errorf("%s: allowed(%q, %s) = %v, want %v", c.name, c.ua, c.path, got, c.want)
		}
	}
}

func TestRobotsEmptyDisallowMeansAllow(t *testing.T) {
	// "Disallow:"（空值）语义 = 该组不限制（组存在，但规则为空）。
	rc := newRobotsCache()
	rc.store(mustURL(t, "https://example.com/x"), "User-agent: blogroamcrawler\nDisallow:\n")
	u := mustURL(t, "https://example.com/anything")
	if !rc.allowed("BlogRoamCrawler/0.1", u) {
		t.Error("空 Disallow 组应放行")
	}
}

func TestRobotsTiePrefersAllow(t *testing.T) {
	// 同长 Allow / Disallow → Allow 胜出。
	rc := newRobotsCache()
	rc.store(mustURL(t, "https://example.com/x"), "User-agent: *\nDisallow: /a\nAllow: /a\n")
	u := mustURL(t, "https://example.com/a")
	if !rc.allowed("Bot/1", u) {
		t.Error("同长规则应取 Allow")
	}
}

func TestRobotsMissingEntryAllows(t *testing.T) {
	// 未获取到（获取失败放行）或 404（存空）→ 允许。
	rc := newRobotsCache()
	u := mustURL(t, "https://fresh.example.com/private")
	if !rc.allowed("Bot/1", u) {
		t.Error("无缓存条目应放行")
	}
	rc.store(mustURL(t, "https://fresh.example.com/private"), "")
	if !rc.allowed("Bot/1", u) {
		t.Error("空 robots（404）应放行")
	}
}
