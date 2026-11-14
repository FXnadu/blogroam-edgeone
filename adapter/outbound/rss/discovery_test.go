package rss

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"blogroam/core/model"
)

// T-2.13：自动发现的候选生成顺序、同站约束、白名单与 feed 即时验证。
// 全部走本地 httptest（结构 §10.2：不发真实网络请求）。

func newDiscoveryFetcher(t *testing.T) *Fetcher {
	t.Helper()
	f, err := NewFetcher(FetcherOptions{
		Client: Options{AllowLoopback: true, Logger: discardLogger()},
		Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewFetcher: %v", err)
	}
	return f
}

func TestAlternateLinksParsing(t *testing.T) {
	html := `<!doctype html><html><head>
<link rel="alternate" type="application/rss+xml" href="/feed.xml">
<LINK REL='alternate' TYPE='application/atom+xml' HREF=https://same.example/atom.xml>
<link rel=alternate type=application/feed+json href=/json>
<link rel="alternate" hreflang="en" type="text/html" href="/en/">
<link rel="stylesheet" type="text/css" href="/style.css">
</head></html>`
	got := alternateLinks([]byte(html))
	want := []string{"/feed.xml", "https://same.example/atom.xml", "/json"}
	if len(got) != len(want) {
		t.Fatalf("解析出 %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 个 href = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestDiscovererCandidatesHomepageLinkFirst(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			w.WriteHeader(http.StatusNotFound)
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<html><head>
<link rel="alternate" type="application/rss+xml" href="/atom.xml">
<link rel="alternate" type="application/rss+xml" href="https://elsewhere.example/feed">
<link rel="alternate" type="text/html" hreflang="en" href="/en">
</head></html>`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	d := newDiscoveryFetcher(t).Discoverer()
	src := &model.Source{
		ID: "disc-1", SiteURL: srv.URL + "/", FeedURL: srv.URL + "/old-feed",
		Status: model.BlogStatusAbnormal,
	}
	got, err := d.Candidates(context.Background(), src)
	if err != nil {
		t.Fatalf("Candidates: %v", err)
	}
	if len(got) == 0 || got[0].URL != srv.URL+"/atom.xml" || got[0].From != "homepage_link" {
		t.Fatalf("首页 link 应排第一，实际 %+v", got)
	}
	// 跨站与 text/html 候选必须被丢弃；同时 /atom.xml 不能重复出现两次。
	seen := map[string]int{}
	for _, c := range got {
		seen[c.URL]++
		if strings.Contains(c.URL, "elsewhere.example") || strings.HasSuffix(c.URL, "/en") {
			t.Fatalf("出现非法候选 %q（跨站或非 feed）", c.URL)
		}
		if !strings.HasPrefix(c.URL, srv.URL) {
			t.Fatalf("出现非同站候选 %q", c.URL)
		}
	}
	for u, n := range seen {
		if n != 1 {
			t.Fatalf("候选 %q 重复 %d 次", u, n)
		}
	}
	for _, p := range commonFeedPaths {
		if seen[srv.URL+p] != 1 {
			t.Fatalf("缺常见路径候选 %q：%+v", p, got)
		}
	}
	if len(got) > defaultMaxCandidates {
		t.Fatalf("候选数超过上限：%d", len(got))
	}
}

func TestDiscovererCommonPathFallbackWhenHomepageDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError) // 首页与 robots 都失败
	}))
	defer srv.Close()

	d := newDiscoveryFetcher(t).Discoverer()
	src := &model.Source{ID: "disc-2", SiteURL: srv.URL + "/", FeedURL: srv.URL + "/feed"}
	got, err := d.Candidates(context.Background(), src)
	if err != nil {
		t.Fatalf("首页失败时不应报错: %v", err)
	}
	if len(got) != len(commonFeedPaths) {
		t.Fatalf("首页不可达应仍有 %d 个常见路径候选，实际 %+v", len(commonFeedPaths), got)
	}
	for _, c := range got {
		if c.From != "common_path" {
			t.Fatalf("候选 %+v 的 From 应为 common_path", c)
		}
	}
}

func TestDiscovererVerifyFeed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			w.WriteHeader(http.StatusNotFound)
		case "/good":
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = w.Write(loadFixture(t, "rss.xml"))
		case "/empty":
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = w.Write(loadFixture(t, "empty.xml"))
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<html>not a feed</html>")
		}
	}))
	defer srv.Close()

	d := newDiscoveryFetcher(t).Discoverer()
	ctx := context.Background()
	if ok, err := d.VerifyFeed(ctx, srv.URL+"/good"); err != nil || !ok {
		t.Fatalf("合法 feed 应通过: ok=%v err=%v", ok, err)
	}
	if ok, _ := d.VerifyFeed(ctx, srv.URL+"/empty"); ok {
		t.Fatal("0 条目的空 feed 不应通过（E-10-13）")
	}
	if ok, _ := d.VerifyFeed(ctx, srv.URL+"/html"); ok {
		t.Fatal("HTML 页面不应被当作 feed 通过")
	}
	// 内网地址必须在验证入口被白名单拒绝。
	if ok, err := d.VerifyFeed(ctx, "http://169.254.169.254/latest/meta-data/"); ok || err == nil {
		t.Fatalf("云元数据地址应被拒绝: ok=%v err=%v", ok, err)
	}
}
