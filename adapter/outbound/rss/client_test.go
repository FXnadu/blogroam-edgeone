package rss

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// client_test.go 覆盖 T-2.9 的可见行为（全部走本地 httptest，
// 结构 §10.2：不发真实网络请求）。测试 Client 用 AllowLoopback 逃生口
// 走 127.0.0.1，SSRF 对环回之外的目标仍然生效。

func newTestClient(t *testing.T, mutate func(*Options)) *Client {
	t.Helper()
	opts := Options{
		AllowLoopback: true,
		Logger:        discardLogger(),
	}
	if mutate != nil {
		mutate(&opts)
	}
	c, err := NewClient(opts)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestFetch200Then304(t *testing.T) {
	const etag = `"v1"`
	fetched := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			w.WriteHeader(http.StatusNotFound) // 无 robots：放行
		case "/feed":
			fetched++
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified) // UC-09-05
				return
			}
			if r.Header.Get("User-Agent") == "" {
				t.Error("请求应带明确 UA（X-04 S-01）")
			}
			w.Header().Set("ETag", etag)
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = io.WriteString(w, string(loadFixture(t, "rss.xml")))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, nil)

	// 第一轮：200 + 响应体。
	res, err := c.Fetch(context.Background(), srv.URL+"/feed", Validators{})
	if err != nil {
		t.Fatalf("第一轮抓取失败: %v", err)
	}
	if res.NotModified || res.Body == nil || res.ETag != etag {
		t.Fatalf("第一轮应得到 200 + ETag: %+v", res)
	}
	if _, err := Parse(res.Body, testOptions()); err != nil {
		t.Fatalf("第一轮响应体应可解析: %v", err)
	}

	// 第二轮：带验证器 → 304，不重复解析入库（E-09-09）。
	res2, err := c.Fetch(context.Background(), srv.URL+"/feed", Validators{ETag: res.ETag})
	if err != nil {
		t.Fatalf("第二轮抓取失败: %v", err)
	}
	if !res2.NotModified || res2.Body != nil {
		t.Fatalf("第二轮应得到 304 无响应体: %+v", res2)
	}
	if fetched != 2 {
		t.Errorf("服务端应收到两次 feed 请求，实际 %d", fetched)
	}
}

func TestFetchGzip(t *testing.T) {
	payload := string(loadFixture(t, "atom.xml"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Accept-Encoding") != "gzip" {
			t.Errorf("应手动声明 Accept-Encoding: gzip，得到 %q", r.Header.Get("Accept-Encoding"))
		}
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = io.WriteString(zw, payload)
		_ = zw.Close()
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Type", "application/atom+xml")
		_, _ = w.Write(buf.Bytes())
	}))
	defer srv.Close()
	c := newTestClient(t, nil)

	res, err := c.Fetch(context.Background(), srv.URL+"/atom.xml", Validators{})
	if err != nil {
		t.Fatalf("gzip 抓取失败: %v", err)
	}
	if res.Body == nil || !bytes.Contains(res.Body, []byte("Atom 测试源")) {
		t.Fatalf("gzip 响应体未正确解压")
	}
}

func TestFetchTooLargeRaw(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(bytes.Repeat([]byte("x"), 4<<10))
	}))
	defer srv.Close()
	c := newTestClient(t, func(o *Options) { o.MaxBodyBytes = 1024 })

	_, err := c.Fetch(context.Background(), srv.URL+"/big", Validators{})
	var large *TooLargeError
	if !errors.As(err, &large) || large.Kind != "raw" {
		t.Fatalf("应得到 raw 上限错误（E-09-07），得到 %v", err)
	}
	if got := Reason(err); got != "body_too_large_raw" {
		t.Errorf("Reason 应为 body_too_large_raw，得到 %q", got)
	}
}

func TestFetchGzipBomb(t *testing.T) {
	// 压缩后很小、解压后超限（E-09-07 解压炸弹）。
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = io.WriteString(zw, strings.Repeat("炸", 4096))
	_ = zw.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(buf.Bytes())
	}))
	defer srv.Close()
	c := newTestClient(t, func(o *Options) { o.MaxDecompressedBytes = 1024 })

	_, err := c.Fetch(context.Background(), srv.URL+"/bomb", Validators{})
	var large *TooLargeError
	if !errors.As(err, &large) || large.Kind != "decompressed" {
		t.Fatalf("应得到 decompressed 上限错误，得到 %v", err)
	}
}

func TestFetchRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			w.WriteHeader(http.StatusNotFound)
		case "/r/1":
			http.Redirect(w, r, "/r/2", http.StatusFound)
		case "/r/2":
			http.Redirect(w, r, "/r/3", http.StatusFound)
		case "/r/3":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/final":
			_, _ = io.WriteString(w, string(loadFixture(t, "empty.xml")))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 3 跳在默认上限（5）内 → 成功。
	c := newTestClient(t, nil)
	res, err := c.Fetch(context.Background(), srv.URL+"/r/1", Validators{})
	if err != nil {
		t.Fatalf("3 跳重定向应成功: %v", err)
	}
	if res.Redirects != 3 {
		t.Errorf("跳数 = %d, want 3", res.Redirects)
	}
	if !strings.HasSuffix(res.FinalURL, "/final") {
		t.Errorf("最终 URL: %q", res.FinalURL)
	}

	// 上限 2 → RedirectError（E-09-08）。
	c2 := newTestClient(t, func(o *Options) { o.MaxRedirects = 2 })
	_, err = c2.Fetch(context.Background(), srv.URL+"/r/1", Validators{})
	var redir *RedirectError
	if !errors.As(err, &redir) {
		t.Fatalf("应得到 RedirectError，得到 %v", err)
	}
	if got := Reason(err); got != "too_many_redirects" {
		t.Errorf("Reason 应为 too_many_redirects，得到 %q", got)
	}
}

func TestFetchRedirectToMetadataBlocked(t *testing.T) {
	// 重定向到云元数据地址：每一跳过白名单（X-04 S-01），即便测试
	// 逃生口开着（环回放行 ≠ 链路本地放行）。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer srv.Close()
	c := newTestClient(t, nil)

	_, err := c.Fetch(context.Background(), srv.URL+"/trap", Validators{})
	var b *BlockedError
	if !errors.As(err, &b) || b.Rule != RuleLinkLocal {
		t.Fatalf("重定向到元数据应被拒绝（ssrf_link_local），得到 %v", err)
	}
}

func TestFetchRobotsDisallowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			_, _ = io.WriteString(w, "User-agent: *\nDisallow: /private\n")
		case "/private/feed.xml":
			t.Error("被 robots 禁止的路径不应被请求")
			w.WriteHeader(http.StatusOK)
		case "/open/feed.xml":
			_, _ = io.WriteString(w, string(loadFixture(t, "empty.xml")))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, nil)

	_, err := c.Fetch(context.Background(), srv.URL+"/private/feed.xml", Validators{})
	var b *BlockedError
	if !errors.As(err, &b) || b.Rule != RuleRobotsDeny {
		t.Fatalf("robots 禁止应返回 robots_disallowed，得到 %v", err)
	}

	// robots.txt 的缓存只命中一次；未被禁止的路径正常抓取。
	if _, err := c.Fetch(context.Background(), srv.URL+"/open/feed.xml", Validators{}); err != nil {
		t.Fatalf("开放路径不应被 robots 拦截: %v", err)
	}
}

func TestFetchTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		time.Sleep(500 * time.Millisecond)
		_, _ = io.WriteString(w, "late")
	}))
	defer srv.Close()
	c := newTestClient(t, func(o *Options) { o.Timeout = 100 * time.Millisecond })

	_, err := c.Fetch(context.Background(), srv.URL+"/slow", Validators{})
	var te *TimeoutError
	if !errors.As(err, &te) {
		t.Fatalf("慢源应超时（E-09-02），得到 %v", err)
	}
	if got := Reason(err); got != "timeout" {
		t.Errorf("Reason 应为 timeout，得到 %q", got)
	}
}

func TestFetchBadStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusGone) // 410：F-07 连续失败计数入口
	}))
	defer srv.Close()
	c := newTestClient(t, nil)

	_, err := c.Fetch(context.Background(), srv.URL+"/gone", Validators{})
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusGone {
		t.Fatalf("应得到 StatusError(410)，得到 %v", err)
	}
	if got := Reason(err); got != "http_4xx" {
		t.Errorf("Reason 应为 http_4xx，得到 %q", got)
	}
}

func TestFetchSSRFBlockedBeforeRequest(t *testing.T) {
	// 生产口径的 Client（无逃生口）：内网目标在发出任何请求前被拒。
	c, err := NewClient(Options{Logger: discardLogger()})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{
		"http://127.0.0.1:8080/feed",
		"http://10.0.0.1/feed.xml",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"ftp://example.com/feed",
	} {
		_, err := c.Fetch(context.Background(), target, Validators{})
		var b *BlockedError
		if !errors.As(err, &b) {
			t.Errorf("%q 应被 SSRF 白名单拒绝，得到 %v", target, err)
		}
	}
}
