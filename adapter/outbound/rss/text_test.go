package rss

import (
	"testing"
	"time"
)

// ---- text.go（E-10-05 摘要纯文本化 / F-1.2 截断） ----

func TestHTMLToText(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"纯文本透传", "hello 世界", "hello 世界"},
		{"剥标签", "<p>你好<b>世界</b></p>", "你好世界"},
		{"标签内引号含尖括号", `<a href="?a=1>b" title="x>">文本</a>`, "文本"},
		{"实体解码", "A &amp; B &lt;C&gt; &#39;D&#39;", "A & B <C> 'D'"},
		{"空白折叠", "第一行\n\t 第二行   第三行", "第一行 第二行 第三行"},
		{"nbsp折叠", "a\u00a0\u00a0b", "a b"},
		{"源方二次转义（CDATA 内 &lt;p&gt;）", "&lt;p&gt;第一段&lt;/p&gt;\n&lt;p&gt;第二段&lt;/p&gt;", "第一段 第二段"},
		{"非标签尖括号不被误剥", "a &lt; C &gt; b", "a < C > b"},
	}
	for _, c := range cases {
		if got := htmlToText(c.in); got != c.want {
			t.Errorf("%s: htmlToText(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestTruncateRunes(t *testing.T) {
	s := ""
	for i := 0; i < 300; i++ {
		s += "字"
	}
	if got := truncateRunes(s, 200); len([]rune(got)) != 200 {
		t.Errorf("截断后应恰为 200 字，得到 %d", len([]rune(got)))
	}
	if got := truncateRunes("短文本", 200); got != "短文本" {
		t.Errorf("未超长不应截断: %q", got)
	}
	if got := truncateRunes(s, 0); got != "" {
		t.Errorf("上限 0 应得空串: %q", got)
	}
	// 混合中英文按字符计数（F-1.2「200 字」）
	mixed := "abc字" + s[:99] // 3 + 1 + 99 = 103 字符
	if got := truncateRunes(mixed, 103); got != mixed {
		t.Error("混合文本 103 字符截断不符")
	}
}

// ---- urlnorm.go（normalized_url / E-10-12） ----

func TestNormalizeURL(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{
			"去 utm 且参数排序",
			"https://Blog.Example.com/p?utm_source=rss&id=42&utm_medium=feed",
			"https://blog.example.com/p?id=42",
		},
		{
			"其他追踪参数",
			"http://example.com/p?spm=1001&gclid=X&q=1",
			"http://example.com/p?q=1",
		},
		{
			"大小写与默认端口",
			"HTTP://Example.COM:80/a",
			"http://example.com/a",
		},
		{
			"https 默认端口",
			"https://example.com:443/a",
			"https://example.com/a",
		},
		{
			"非默认端口保留",
			"https://example.com:8443/a",
			"https://example.com:8443/a",
		},
		{
			"去 fragment",
			"https://example.com/a#section",
			"https://example.com/a",
		},
		{
			"空路径补斜杠",
			"https://example.com",
			"https://example.com/",
		},
		{
			"同参数不同顺序归一",
			"https://example.com/p?b=2&a=1",
			"https://example.com/p?a=1&b=2",
		},
		{
			"路径大小写保留",
			"https://example.com/Path/Case",
			"https://example.com/Path/Case",
		},
	}
	for _, c := range cases {
		got, err := NormalizeURL(c.in)
		if err != nil {
			t.Errorf("%s: NormalizeURL(%q) 报错 %v", c.name, c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s: NormalizeURL(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestNormalizeURLErrors(t *testing.T) {
	for _, bad := range []string{"/relative", "ftp://example.com/x", "example.com", "://missing-scheme"} {
		if _, err := NormalizeURL(bad); err == nil {
			t.Errorf("NormalizeURL(%q) 应报错", bad)
		}
	}
}

func TestValidateItemURL(t *testing.T) {
	g := NewGuard() // 生产口径：不放行内网
	ok := []string{
		"https://blog.example.com/posts/1?utm_source=rss",
		"http://93.184.216.34/index.html",
	}
	for _, u := range ok {
		if err := validateItemURL(u, g); err != nil {
			t.Errorf("validateItemURL(%q) 不应报错: %v", u, err)
		}
	}
	bad := map[string]string{
		"/relative":         "相对地址",
		"ftp://x.com/a":     "非 http(s)",
		"http://10.0.0.5/a": "内网字面量",
		"https://[::1]/a":   "IPv6 环回",
	}
	for u, why := range bad {
		if err := validateItemURL(u, g); err == nil {
			t.Errorf("validateItemURL(%q)（%s）应报错", u, why)
		}
	}
}

// ---- timefallback.go（F-10 §4 兜底规则 / E-10-04） ----

var testNow = time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)

func TestResolvePublished(t *testing.T) {
	pub := testNow.Add(-48 * time.Hour)
	upd := testNow.Add(-24 * time.Hour)

	// 规则 1：published 合法 → 采用
	got, reason := ResolvePublished(pub, upd, testNow, DefaultFutureTolerance)
	if !got.Equal(pub) || reason != FallbackNone {
		t.Errorf("规则 1 失败: %v %q", got, reason)
	}
	// 规则 2：published 缺失 → updated
	got, reason = ResolvePublished(time.Time{}, upd, testNow, DefaultFutureTolerance)
	if !got.Equal(upd) || reason != FallbackUpdated {
		t.Errorf("规则 2 失败: %v %q", got, reason)
	}
	// 规则 2 尽头：都缺失 → first_seen
	got, reason = ResolvePublished(time.Time{}, time.Time{}, testNow, DefaultFutureTolerance)
	if !got.Equal(testNow) || reason != FallbackFirstSeen {
		t.Errorf("规则 2 尽头失败: %v %q", got, reason)
	}
	// 规则 3：未来时间（超过容忍窗口）→ first_seen
	future := testNow.Add(30 * time.Hour) // 容忍 24h
	got, reason = ResolvePublished(future, time.Time{}, testNow, DefaultFutureTolerance)
	if !got.Equal(testNow) || reason != FallbackFuture {
		t.Errorf("规则 3 失败: %v %q", got, reason)
	}
	// 容忍窗口内的小幅未来时间仍采用（feed 时钟轻微超前常见）
	slight := testNow.Add(2 * time.Hour)
	got, reason = ResolvePublished(slight, time.Time{}, testNow, DefaultFutureTolerance)
	if !got.Equal(slight) || reason != FallbackNone {
		t.Errorf("容忍窗口内失败: %v %q", got, reason)
	}
}
