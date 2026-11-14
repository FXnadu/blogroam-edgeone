package rss

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"blogroam/core/model"
)

// T-2.9 剩余：Fetch 从 Source 带上轮验证器发条件请求，200 回填本轮值，
// 304 沿用传入值；ValidatorsOf 把值交还给 crawl 轮持久化。
func TestFetcherCarriesValidatorsAcrossFetches(t *testing.T) {
	const (
		etagV1 = `"v1"`
		etagV2 = `"v2"`
		lmV1   = "Wed, 21 Oct 2015 07:28:00 GMT"
		lmV2   = "Thu, 22 Oct 2015 07:28:00 GMT"
	)
	var seenIfNoneMatch, seenIfModifiedSince string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			w.WriteHeader(http.StatusNotFound)
		case "/feed":
			seenIfNoneMatch = r.Header.Get("If-None-Match")
			seenIfModifiedSince = r.Header.Get("If-Modified-Since")
			if seenIfNoneMatch == etagV2 {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", etagV2)
			w.Header().Set("Last-Modified", lmV2)
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = io.WriteString(w, string(loadFixture(t, "rss.xml")))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	f, err := NewFetcher(FetcherOptions{
		Client: Options{AllowLoopback: true, Logger: discardLogger()},
		Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewFetcher: %v", err)
	}
	src := &model.Source{ID: "src-1", FeedURL: srv.URL + "/feed", ETag: etagV1, LastModified: lmV1}

	feed, err := f.Fetch(context.Background(), src)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(feed.Items) == 0 {
		t.Fatal("首次抓取应解析出条目")
	}
	if seenIfNoneMatch != etagV1 || seenIfModifiedSince != lmV1 {
		t.Fatalf("条件请求头未带上轮验证器: %q / %q", seenIfNoneMatch, seenIfModifiedSince)
	}
	etag, lm := f.ValidatorsOf(src.ID)
	if etag != etagV2 || lm != lmV2 {
		t.Fatalf("200 未回填本轮验证器: %q / %q", etag, lm)
	}

	// 模拟下一轮：把持久化后的值放回 Source，服务器返回 304。
	src.ETag, src.LastModified = etag, lm
	feed, err = f.Fetch(context.Background(), src)
	if err != nil {
		t.Fatalf("fetch 304: %v", err)
	}
	if len(feed.Items) != 0 || !f.WasNotModified(src.ID) {
		t.Fatal("304 应表达为空 Items + nil error，且被 probe 记录")
	}
	etag, lm = f.ValidatorsOf(src.ID)
	if etag != etagV2 || lm != lmV2 {
		t.Fatalf("304 应沿用上一轮验证器，实际 %q / %q", etag, lm)
	}
}
