// rssdemo 是 T-2.6 / T-2.9 / T-2.10 的交付 demo（后端 B · 第 1 周）：
// 10 个真实 feed 走「SSRF 防护 → robots → 条件请求 → 解析」全链路，
// 产出结构化文章 JSON（字段对齐 X-01 卡片投影 + X-02 articles 列）。
//
// 两轮抓取演示 T-2.9 完成条件：第一轮记录 ETag/Last-Modified，
// 第二轮带验证器重取 —— 支持 304 的源不重复解析（F-09 B-09-02）。
//
// 注意：单源超时的生产口径是 10 秒（需求 4.3，F-09 在 worker pool
// 层执行）；本 demo 的 -timeout 旗标只是让演示能在跨境网络环境跑完，
// 默认值仍为 10s。失败重试一次镜像 F-09 B-09-04 的口径（正式实现
// 属 T-2.5 worker pool）。
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"blogroam/adapter/outbound/rss"
)

// cst 是统一北京时间（X-02 §1.2 展示口径；落库为 unix 秒）。
var cst = time.FixedZone("CST", 8*3600)

type feedSpec struct {
	url  string
	name string
}

// DemoArticle = rss.Article + 按天分组投影（F-01 day_group）。
type DemoArticle struct {
	rss.Article
	DayGroup string `json:"day_group"`
}

type fetchLog struct {
	Status       int    `json:"status"`
	NotModified  bool   `json:"not_modified,omitempty"`
	BytesRead    int64  `json:"bytes_read"`
	Redirects    int    `json:"redirects"`
	DurationMS   int64  `json:"duration_ms"`
	ContentType  string `json:"content_type,omitempty"`
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"last_modified,omitempty"`
	FinalURL     string `json:"final_url,omitempty"`
}

type parseLog struct {
	Articles     int               `json:"articles"`
	Dropped      int               `json:"dropped"`
	DroppedItems []rss.DroppedItem `json:"dropped_items,omitempty"`
	FeedTitle    string            `json:"feed_title,omitempty"`
	SiteURL      string            `json:"site_url,omitempty"`
}

type feedOutcome struct {
	Name     string        `json:"name"`
	URL      string        `json:"url"`
	OK       bool          `json:"ok"`
	Format   string        `json:"format,omitempty"`
	Fetch    *fetchLog     `json:"fetch,omitempty"`
	Parse    *parseLog     `json:"parse,omitempty"`
	Reason   string        `json:"reason,omitempty"` // rss.Reason 枚举（F-09 error_summary 口径）
	Error    string        `json:"error,omitempty"`
	Articles []DemoArticle `json:"articles,omitempty"`
	// SecondPass 是第二轮（带验证器）的结果：304 → 不重复解析入库。
	SecondPass *secondPass `json:"second_pass,omitempty"`
}

type secondPass struct {
	Status      int    `json:"status"`
	NotModified bool   `json:"not_modified"`
	Reason      string `json:"reason,omitempty"`
	Error       string `json:"error,omitempty"`
}

type demoReport struct {
	GeneratedAt string        `json:"generated_at"`
	Config      demoConfig    `json:"config"`
	Summary     demoSummary   `json:"summary"`
	Feeds       []feedOutcome `json:"feeds"`
}

type demoConfig struct {
	Feeds       string `json:"feeds"`
	Concurrency int    `json:"concurrency"`
	Timeout     string `json:"timeout"`
	UserAgent   string `json:"user_agent"`
	Pass2Delay  string `json:"pass2_delay"`
}

type demoSummary struct {
	FeedsDue   int `json:"feeds_due"`
	FeedsOK    int `json:"feeds_ok"`
	Failed     int `json:"failed"`
	Articles   int `json:"articles"`
	Dropped    int `json:"dropped"`
	Skipped304 int `json:"skipped_304"`
}

func main() {
	feedsPath := flag.String("feeds", "feeds.txt", "feed 清单文件（每行 URL，# 后为备注名）")
	outPath := flag.String("out", "demo-output.json", "结果 JSON 输出路径")
	concurrency := flag.Int("concurrency", 4, "并发 worker 数（demo 用小值；生产 20 见需求 4.3）")
	timeout := flag.Duration("timeout", 10*time.Second, "单源超时（生产口径 10s，需求 4.3）")
	flag.Parse()

	feeds, err := loadFeeds(*feedsPath)
	if err != nil {
		fatal("读取 feed 清单失败: %v", err)
	}

	runID := newRunID()
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	log = log.With("run_id", runID, "component", "crawl")

	client, err := rss.NewClient(rss.Options{
		Logger:   log,
		Timeout:  *timeout,
		Resolver: nil,
	})
	if err != nil {
		fatal("构造 HTTP 客户端失败: %v", err)
	}

	start := time.Now()
	log.Info("crawl_round_start", "feature", "F-09", "sources", len(feeds), "concurrency", *concurrency, "timeout_ms", timeout.Milliseconds())

	// ---- 第一轮：抓取 + 解析 ----
	outcomes := make([]feedOutcome, len(feeds))
	g, ctx := errgroup.WithContext(context.Background())
	g.SetLimit(*concurrency)
	var mu sync.Mutex
	for i, f := range feeds {
		g.Go(func() error {
			oc := fetchAndParse(ctx, client, f, log)
			mu.Lock()
			outcomes[i] = oc
			mu.Unlock()
			return nil // 单源异常不阻塞整轮（需求 4.4）
		})
	}
	_ = g.Wait()

	// ---- 第二轮：带验证器重取，演示 304（T-2.9 完成条件） ----
	g2, ctx2 := errgroup.WithContext(context.Background())
	g2.SetLimit(*concurrency)
	for i := range outcomes {
		feeds_i := feeds[i]
		if !outcomes[i].OK || (outcomes[i].Fetch.ETag == "" && outcomes[i].Fetch.LastModified == "") {
			continue // 失败源与无验证器源不重取（无验证器时 304 无从谈起）
		}
		oc := &outcomes[i]
		g2.Go(func() error {
			v := rss.Validators{ETag: oc.Fetch.ETag, LastModified: oc.Fetch.LastModified}
			res, err := client.Fetch(ctx2, feeds_i.url, v)
			sp := &secondPass{}
			if err != nil {
				sp.Reason, sp.Error = rss.Reason(err), err.Error()
			} else {
				sp.Status, sp.NotModified = res.StatusCode, res.NotModified
			}
			oc.SecondPass = sp
			if sp.NotModified {
				log.Info("source_fetch_not_modified", "feature", "F-09", "source_id", feeds_i.name, "skipped_parse", true)
			}
			return nil
		})
	}
	_ = g2.Wait()

	report := buildReport(outcomes, *feedsPath, *concurrency, *timeout)
	report.GeneratedAt = time.Now().In(cst).Format(time.RFC3339)

	// ---- stdout 摘要 ----
	printSummary(os.Stdout, report)

	if err := writeJSON(*outPath, report); err != nil {
		fatal("写出结果失败: %v", err)
	}
	fmt.Fprintf(os.Stdout, "\n结构化结果已写入 %s（含每篇文章字段）\n", *outPath)

	log.Info("crawl_round_end", "feature", "F-09",
		"sources", report.Summary.FeedsDue,
		"ok", report.Summary.FeedsOK,
		"failed", report.Summary.Failed,
		"skipped_304", report.Summary.Skipped304,
		"articles", report.Summary.Articles,
		"duration_ms", time.Since(start).Milliseconds())

	if report.Summary.FeedsOK != len(feeds) {
		os.Exit(1)
	}
}

// fetchAndParse 完成单源的「抓取（失败重试一次）→ 解析」链路。
func fetchAndParse(ctx context.Context, client *rss.Client, f feedSpec, log *slog.Logger) feedOutcome {
	oc := feedOutcome{Name: f.name, URL: f.url}

	res, err := client.Fetch(ctx, f.url, rss.Validators{})
	if err != nil {
		// 失败重试一次（F-09 B-09-04 的口径；正式实现在 worker pool）
		log.Warn("source_fetch_failed", "feature", "F-09", "source_id", f.name, "reason", rss.Reason(err), "attempt", 1)
		res, err = client.Fetch(ctx, f.url, rss.Validators{})
		if err != nil {
			oc.Reason, oc.Error = rss.Reason(err), err.Error()
			log.Warn("source_fetch_failed", "feature", "F-09", "source_id", f.name, "reason", oc.Reason, "attempt", 2)
			return oc
		}
	}
	oc.Fetch = &fetchLog{
		Status:       res.StatusCode,
		BytesRead:    res.BytesRead,
		Redirects:    res.Redirects,
		DurationMS:   res.Duration.Milliseconds(),
		ContentType:  res.ContentType,
		ETag:         res.ETag,
		LastModified: res.LastModified,
		FinalURL:     res.FinalURL,
	}
	if res.Redirects > 0 {
		log.Info("source_fetch_redirected", "feature", "F-09", "source_id", f.name, "redirects", res.Redirects, "final_url", res.FinalURL)
	}

	pr, err := rss.Parse(res.Body, rss.ParseOptions{})
	if err != nil {
		oc.Reason, oc.Error = "parse_failed", err.Error()
		log.Warn("source_parse_failed", "feature", "F-10", "source_id", f.name, "reason", oc.Reason)
		return oc
	}
	oc.OK = true
	oc.Format = pr.Feed.Format
	oc.Parse = &parseLog{
		Articles:     len(pr.Articles),
		Dropped:      len(pr.Dropped),
		DroppedItems: pr.Dropped,
		FeedTitle:    pr.Feed.Title,
		SiteURL:      pr.Feed.SiteURL,
	}
	oc.Articles = make([]DemoArticle, 0, len(pr.Articles))
	for _, a := range pr.Articles {
		// 时间兜底留痕（X-03 §4 必记事件）
		if a.PublishedFrom != "" {
			log.Warn("parse_time_fallback", "feature", "F-10", "source_id", f.name, "reason", a.PublishedFrom)
		}
		da := DemoArticle{Article: a}
		da.PublishedAt = a.PublishedAt.In(cst) // 展示统一 +08:00（X-02 §1.2）
		da.DayGroup = dayGroup(a.PublishedAt)
		oc.Articles = append(oc.Articles, da)
	}
	log.Info("source_fetch_ok", "feature", "F-09", "source_id", f.name,
		"format", pr.Feed.Format, "articles", len(pr.Articles),
		"dropped", len(pr.Dropped), "duration_ms", oc.Fetch.DurationMS,
		"bytes", oc.Fetch.BytesRead)
	return oc
}

func dayGroup(t time.Time) string {
	return t.In(cst).Format("2006-01-02")
}

func buildReport(outcomes []feedOutcome, feedsPath string, concurrency int, timeout time.Duration) *demoReport {
	rep := &demoReport{
		Config: demoConfig{
			Feeds:       feedsPath,
			Concurrency: concurrency,
			Timeout:     timeout.String(),
			UserAgent:   rss.DefaultUserAgent,
		},
		Feeds: outcomes,
	}
	rep.Summary.FeedsDue = len(outcomes)
	for _, oc := range outcomes {
		if oc.OK {
			rep.Summary.FeedsOK++
			rep.Summary.Articles += oc.Parse.Articles
			rep.Summary.Dropped += oc.Parse.Dropped
		} else {
			rep.Summary.Failed++
		}
		if oc.SecondPass != nil && oc.SecondPass.NotModified {
			rep.Summary.Skipped304++
		}
	}
	return rep
}

func printSummary(w io.Writer, rep *demoReport) {
	fmt.Fprintf(w, "blogroam 抓取 adapter demo · %s\n", rep.GeneratedAt)
	fmt.Fprintf(w, "参数：并发 %d · 单源超时 %s · UA %q\n", rep.Config.Concurrency, rep.Config.Timeout, rep.Config.UserAgent)
	fmt.Fprintln(w, strings.Repeat("─", 72))
	for i, oc := range rep.Feeds {
		status := fmt.Sprintf("%d 篇 / 丢弃 %d", oc.Parse.Articles, oc.Parse.Dropped)
		pass2 := "—"
		if oc.SecondPass != nil {
			if oc.SecondPass.NotModified {
				pass2 = "304 跳过解析 ✓"
			} else {
				pass2 = fmt.Sprintf("HTTP %d", oc.SecondPass.Status)
			}
		}
		mark := "✓"
		if !oc.OK {
			mark, status, pass2 = "✗", "失败", oc.Reason
		}
		fmt.Fprintf(w, "[%2d] %s %-14s %-18s %s | 第二轮 %s\n",
			i+1, mark, oc.Format, status, firstRunes(oc.Parse.FeedTitle, 24), pass2)
		if oc.OK && len(oc.Articles) > 0 {
			a := oc.Articles[0]
			fmt.Fprintf(w, "      最新：《%s》 %s%s\n",
				firstRunes(a.Title, 34),
				a.PublishedAt.In(cst).Format("2006-01-02 15:04"),
				tagNote(a.Tags))
		}
	}
	fmt.Fprintln(w, strings.Repeat("─", 72))
	fmt.Fprintf(w, "汇总：%d/%d 源成功 · %d 篇结构化文章 · 丢弃 %d 条 · 304 命中 %d 个源\n",
		rep.Summary.FeedsOK, rep.Summary.FeedsDue, rep.Summary.Articles, rep.Summary.Dropped, rep.Summary.Skipped304)
}

func tagNote(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	shown := tags
	if len(shown) > 3 {
		shown = shown[:3]
	}
	return "  [" + strings.Join(shown, ", ") + "]"
}

func firstRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func loadFeeds(path string) ([]feedSpec, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []feedSpec
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var spec feedSpec
		if i := strings.Index(line, "#"); i >= 0 {
			spec.url = strings.TrimSpace(line[:i])
			spec.name = strings.TrimSpace(line[i+1:])
		} else {
			spec.url = line
		}
		if spec.url != "" {
			out = append(out, spec)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return false }) // 保持文件顺序
	return out, nil
}

func writeJSON(path string, rep *demoReport) error {
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func newRunID() string {
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return time.Now().Format("0102150405")
	}
	return hex.EncodeToString(buf[:])
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "rssdemo: "+format+"\n", args...)
	os.Exit(2)
}
