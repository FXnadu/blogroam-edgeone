// Package handler：抓取一轮 RSS 并写入 PostgreSQL。
//
// 路由（由平台按文件路径生成）：POST /api/internal/crawl/tick
//
// 设计约束（都来自平台实测，见 docs/改造方案/个人站重构方案v1.md §11）：
//   - 云函数单次墙上时间上限 120s → 本函数自带 78s 预算 + 每源 6s 超时 + 6 并发，
//     按源游标分片推进；跑不完就记 deadline_exceeded 并留下 cursor，下一轮接着跑；
//   - Data API 单请求单语句、无跨请求事务 → 多步写入一律走 rpc（§0002 的 SQL 函数）；
//   - 构建器会把 cloud-functions 下所有 .go 拍平成单包 → 本文件自包含，不引用本地包。
package handler

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/mmcdole/gofeed"
)

const (
	crawlBudget      = 78 * time.Second // 留在 120s 硬上限内的安全余量（含最后一批抓取 + 入库 + 收尾）
	fetchTimeout     = 6 * time.Second  // 单个源
	maxFeedBytes     = 4 << 20          // 单个 feed 最大读取
	maxItemsPerFeed  = 50               // 单个源单轮最多入库条数
	maxSourcesPerRun = 240              // 单轮最多处理源数，按实际耗时提前截断
	crawlWorkers     = 6                // 单个源「抓取 + 入库」的并发度：串行时 563 个源要跑十几轮
	loadBatch        = crawlWorkers * 4 // 一次读够几批源，减少 Data API 往返
	maxSummaryRunes  = 300
	maxTagsPerItem   = 8
	maxTagLen        = 24
	selfThrottle     = 25 * time.Minute // 无 token 的定时触发下限间隔
)

type pgConf struct {
	base string
	sk   string
}

type sourceRow struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	SiteURL string `json:"site_url"`
	FeedURL string `json:"feed_url"`
	Status  string `json:"status"`
}

type runClaim struct {
	OK       bool   `json:"ok"`
	Reused   bool   `json:"reused"`
	RunID    string `json:"run_id"`
	Cursor   string `json:"cursor"`
	StartedAt int64 `json:"started_at"`
}

type lastRun struct {
	StartedAt int64 `json:"started_at"`
}

type ingestResult struct {
	OK       bool `json:"ok"`
	Inserted int  `json:"inserted"`
	Skipped  int  `json:"skipped"`
}

// Handler 是 /api/internal/crawl/tick 的入口。
func Handler(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"ok": false}
	conf, err := crawlLoadPG()
	if err != nil {
		out["message"] = err.Error()
		crawlWrite(w, http.StatusInternalServerError, out)
		return
	}

	want := strings.TrimSpace(os.Getenv("INTERNAL_TOKEN"))
	got := strings.TrimSpace(r.Header.Get("X-Internal-Token"))
	if got == "" {
		got = strings.TrimSpace(r.URL.Query().Get("token"))
	}
	viaCron := r.URL.Query().Get("cron") == "1"

	if want == "" && got == "" {
		out["message"] = "缺少 INTERNAL_TOKEN 环境变量：拒绝执行"
		crawlWrite(w, http.StatusServiceUnavailable, out)
		return
	}
	if want != "" && got != want {
		if !viaCron {
			out["message"] = "token 不匹配"
			crawlWrite(w, http.StatusUnauthorized, out)
			return
		}
		// 定时触发带不了自定义头，用「上一轮开始时间」自我限流，
		// 让无 token 的调用最多每 selfThrottle 生效一次。
		var recent []lastRun
		q := fmt.Sprintf("crawl_runs?select=started_at&order=started_at.desc&limit=1")
		if err := crawlSelect(conf, q, &recent); err == nil && len(recent) > 0 {
			if time.Since(time.Unix(recent[0].StartedAt, 0)) < selfThrottle {
				out["ok"] = true
				out["skipped"] = "too_soon"
				crawlWrite(w, http.StatusOK, out)
				return
			}
		}
	}

	summary, err := crawlRunRound(conf)
	if err != nil {
		out["message"] = err.Error()
		crawlWrite(w, http.StatusInternalServerError, out)
		return
	}
	out = summary
	out["ok"] = true
	crawlWrite(w, http.StatusOK, out)
}

// crawlRunRound 执行一轮：领轮次 → 按游标拉源 → 抓取入库 → 收尾。
func crawlRunRound(conf pgConf) (map[string]any, error) {
	started := time.Now()
	runID := "run_" + crawlShortID()

	var claim runClaim
	if err := crawlRPC(conf, "claim_next_round", map[string]any{
		"p_stale_seconds": 900,
		"p_new_id":        runID,
	}, &claim); err != nil {
		return nil, fmt.Errorf("claim_next_round: %w", err)
	}

	res := map[string]any{
		"run_id":  claim.RunID,
		"reused":  claim.Reused,
		"cursor":  claim.Cursor,
		"due":     0,
		"ok":      0,
		"failed":  0,
		"inserted": 0,
		"skipped":  0,
		"status":   "completed",
	}
	if claim.RunID == "" {
		return nil, fmt.Errorf("claim_next_round 未返回 run_id")
	}

	cursor := claim.Cursor
	if cursor == "" && !claim.Reused {
		// claim_next_round 给新轮次的 cursor 恒为 null；不接上一轮的游标，
		// 563 个源每轮都会从 id 最小的那批重头抓，永远抓不到后面的源。
		cursor = crawlLastCursor(conf)
		res["cursor"] = cursor
	}
	processed := 0
	failures := make([]map[string]any, 0, 8)

	for processed < maxSourcesPerRun {
		remain := crawlBudget - time.Since(started)
		if remain < fetchTimeout+4*time.Second {
			res["status"] = "deadline_exceeded"
			break
		}

		want := maxSourcesPerRun - processed
		if want > loadBatch {
			want = loadBatch
		}
		sources, err := crawlLoadSources(conf, cursor, want)
		if err != nil {
			return nil, fmt.Errorf("读取 sources: %w", err)
		}
		if len(sources) == 0 {
			cursor = "" // 一轮跑完，下次从头开始
			break
		}

		for start := 0; start < len(sources); start += crawlWorkers {
			if crawlBudget-time.Since(started) < fetchTimeout+4*time.Second {
				res["status"] = "deadline_exceeded"
				break
			}
			end := start + crawlWorkers
			if end > len(sources) {
				end = len(sources)
			}
			batch := sources[start:end]
			outcomes := crawlProcessBatch(conf, batch)
			for i, o := range outcomes {
				processed++
				cursor = batch[i].ID
				res["due"] = processed
				if o.Err != "" {
					res["failed"] = res["failed"].(int) + 1
					failures = append(failures, map[string]any{"id": batch[i].ID, "ok": false, "reason": crawlClip(o.Err, 160)})
					continue
				}
				res["inserted"] = res["inserted"].(int) + o.Inserted
				res["skipped"] = res["skipped"].(int) + o.Skipped
				res["ok"] = res["ok"].(int) + 1
				failures = append(failures, map[string]any{"id": batch[i].ID, "ok": true})
			}
		}
		if res["status"] == "deadline_exceeded" {
			break
		}
	}

	var fin map[string]any
	if err := crawlRPC(conf, "finish_crawl_round", map[string]any{
		"p_run_id": claim.RunID,
		"p_result": map[string]any{
			"status":        res["status"],
			"cursor":        cursor,
			"sources_due":   processed,
			"sources_ok":    res["ok"],
			"sources_failed": res["failed"],
			"sources":       failures,
		},
	}, &fin); err != nil {
		return nil, fmt.Errorf("finish_crawl_round: %w", err)
	}

	res["cursor"] = cursor
	res["elapsed_ms"] = time.Since(started).Milliseconds()
	return res, nil
}

// crawlLastCursor 取上一轮收尾时留下的游标（新轮次自己那行 cursor 是 null，所以过滤掉）。
// 上一轮跑完一整圈时会留下空串，这里原样返回空串即「从头开始」。
func crawlLastCursor(conf pgConf) string {
	var rows []struct {
		Cursor string `json:"cursor"`
	}
	q := "crawl_runs?select=cursor&cursor=not.is.null&order=started_at.desc&limit=1"
	if err := crawlSelect(conf, q, &rows); err != nil || len(rows) == 0 {
		return ""
	}
	return rows[0].Cursor
}

// crawlLoadSources 按 id 游标取下一批源（排除 offline）。
func crawlLoadSources(conf pgConf, cursor string, limit int) ([]sourceRow, error) {
	q := "sources?select=id,name,site_url,feed_url,status&status=neq.offline&order=id.asc&limit=" + fmt.Sprint(limit)
	if cursor != "" {
		q += "&id=gt." + url.QueryEscape(cursor)
	}
	var rows []sourceRow
	if err := crawlSelect(conf, q, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// crawlOutcome 是单个源一轮的处理结果。
type crawlOutcome struct {
	Inserted int
	Skipped  int
	Err      string
}

// crawlProcessBatch 并发处理一批源，结果下标与入参一一对应，调用方据此按序推进游标。
func crawlProcessBatch(conf pgConf, batch []sourceRow) []crawlOutcome {
	out := make([]crawlOutcome, len(batch))
	var wg sync.WaitGroup
	for i := range batch {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			out[i] = crawlProcessSource(conf, batch[i])
		}(i)
	}
	wg.Wait()
	return out
}

// crawlProcessSource 抓一个源并入库；任何一条不合规只丢那一条。
func crawlProcessSource(conf pgConf, src sourceRow) crawlOutcome {
	items, err := crawlFetchFeed(src)
	if err != nil {
		return crawlOutcome{Err: err.Error()}
	}
	if len(items) == 0 {
		return crawlOutcome{}
	}
	var ing ingestResult
	if err := crawlRPC(conf, "ingest_batch", map[string]any{
		"payload": map[string]any{"articles": items},
	}, &ing); err != nil {
		return crawlOutcome{Err: "ingest: " + err.Error()}
	}
	return crawlOutcome{Inserted: ing.Inserted, Skipped: ing.Skipped}
}

// crawlFetchFeed 抓一个源并转换成本轮要入库的条目。任何一条不合规只丢那一条。
func crawlFetchFeed(src sourceRow) ([]map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()

	body, err := crawlFetch(ctx, src.FeedURL)
	if err != nil {
		return nil, err
	}

	fp := gofeed.NewParser()
	feed, err := fp.ParseString(string(body))
	if err != nil {
		return nil, fmt.Errorf("解析失败: %w", err)
	}
	if feed == nil || len(feed.Items) == 0 {
		return nil, nil
	}

	now := time.Now()

	// 无日期条目的兜底：先取本 feed 里最新的一条真实日期，兜底条目按它排序。
	// 直接回落 first_seen（老项目 timefallback 的口径）在 563 个源的规模下会让
	// 单个没写日期的源整批占用首页「最新」，所以这里换成「跟在该源最新一篇之后」。
	var feedLatest time.Time
	for i, it := range feed.Items {
		if i >= maxItemsPerFeed {
			break
		}
		if it == nil {
			continue
		}
		if t, ok := crawlItemDate(it); ok && crawlDatePlausible(t, now) && t.After(feedLatest) {
			feedLatest = t
		}
	}
	if feedLatest.IsZero() {
		feedLatest = now
	}

	out := make([]map[string]any, 0, len(feed.Items))
	for i, it := range feed.Items {
		if i >= maxItemsPerFeed {
			break
		}
		if it == nil {
			continue
		}

		link := strings.TrimSpace(it.Link)
		if link == "" && it.GUID != "" && crawlLooksURL(it.GUID) {
			link = it.GUID
		}
		if err := crawlCheckURL(link); err != nil {
			continue
		}
		norm, err := crawlNormalizeURL(link)
		if err != nil {
			continue
		}
		if crawlIsSocialPost(norm) {
			// 聚合源（如 Hacker News）会把「某条推文」当条目投放，点进去是别人的帖子，
			// 不是博文，不入库。
			continue
		}

		title := crawlClip(strings.TrimSpace(it.Title), 300)
		if title == "" {
			continue
		}

		guid := strings.TrimSpace(it.GUID)
		if len(guid) > 512 {
			guid = ""
		}

		published, ok := crawlPublishedAt(it, now, feedLatest)
		if !ok {
			continue
		}
		tags := crawlTags(it.Categories)

		out = append(out, map[string]any{
			"id":             crawlItemID(src.ID, guid, norm),
			"source_id":      src.ID,
			"guid":           guid,
			"url":            link,
			"normalized_url": norm,
			"title":          title,
			"author":         crawlClip(crawlFirstAuthor(it), 120),
			"published_at":   published.Unix(),
			"summary":        crawlClip(crawlPlainText(it.Description), maxSummaryRunes),
			"tags":           tags,
		})
	}
	return out, nil
}

// crawlFetch 用带 SSRF 校验的 client 拉取 feed，限制体积与超时。
func crawlFetch(ctx context.Context, raw string) ([]byte, error) {
	if err := crawlCheckURL(raw); err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		DialContext: func(c context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupNetIP(c, "ip", host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if err := crawlCheckIP(ip); err != nil {
					return nil, err
				}
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("DNS 无结果: %s", host)
			}
			return dialer.DialContext(c, network, net.JoinHostPort(ips[0].String(), port))
		},
		MaxIdleConns:    2,
		IdleConnTimeout: 30 * time.Second,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   fetchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return fmt.Errorf("重定向过多")
			}
			return crawlCheckURL(req.URL.String())
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "BlogroamBot/1.0 (+https://www.blogroam.com/about/)")
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml;q=0.9, */*;q=0.5")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedBytes))
	if err != nil {
		return nil, err
	}
	return body, nil
}

// crawlSelect 读一张表（PostgREST 单语句）。
func crawlSelect(conf pgConf, query string, out any) error {
	req, err := http.NewRequest(http.MethodGet, conf.base+"/"+query, nil)
	if err != nil {
		return err
	}
	crawlAuth(req, conf.sk)
	resp, err := crawlHTTP().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Data API %d: %s", resp.StatusCode, crawlClip(string(raw), 300))
	}
	return json.Unmarshal(raw, out)
}

// crawlRPC 调一个 SQL 函数；参数必须是「命名参数 → 值」的对象（实测口径）。
func crawlRPC(conf pgConf, fn string, args any, out any) error {
	body, err := json.Marshal(args)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, conf.base+"/rpc/"+fn, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	crawlAuth(req, conf.sk)
	req.Header.Set("Content-Type", "application/json")

	resp, err := crawlHTTP().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("rpc %s %d: %s", fn, resp.StatusCode, crawlClip(string(raw), 300))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func crawlAuth(req *http.Request, sk string) {
	req.Header.Set("apikey", sk)
	req.Header.Set("Authorization", "Bearer "+sk)
}

func crawlHTTP() *http.Client {
	return &http.Client{Timeout: 20 * time.Second}
}

// crawlLoadPG 读取数据库绑定注入的环境变量。
func crawlLoadPG() (pgConf, error) {
	base := strings.TrimSuffix(strings.TrimSpace(os.Getenv("MY_PG_URL")), "/")
	sk := strings.TrimSpace(os.Getenv("MY_PG_SECRET_KEY"))
	if base == "" || sk == "" {
		return pgConf{}, fmt.Errorf("缺少 MY_PG_URL / MY_PG_SECRET_KEY：项目未绑定数据库")
	}
	return pgConf{base: base, sk: sk}, nil
}

// ---------------------------------------------------------------- 校验与归一

var crawlTrackingParams = map[string]struct{}{
	"fbclid": {}, "gclid": {}, "msclkid": {}, "spm": {}, "scm": {},
}

// crawlCheckURL 只放行绝对 http(s)、无内嵌凭据、无未编码危险字符的地址。
func crawlCheckURL(raw string) error {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fmt.Errorf("空 URL")
	}
	u, err := url.Parse(s)
	if err != nil {
		return fmt.Errorf("URL 无法解析: %w", err)
	}
	if !u.IsAbs() || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("非 http(s) 绝对地址")
	}
	if u.User != nil {
		return fmt.Errorf("URL 内嵌凭据")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || strings.ContainsRune("\"'<>\\` ", r) {
			return fmt.Errorf("URL 含未编码危险字符")
		}
	}
	return nil
}

// crawlCheckIP 拒绝内网/环回/链路本地/保留段（含云元数据地址）。
func crawlCheckIP(ip netip.Addr) error {
	ip = ip.Unmap()
	if !ip.IsValid() {
		return fmt.Errorf("非法 IP")
	}
	switch {
	case ip.IsLoopback(), ip.IsUnspecified(), ip.IsMulticast(), ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast():
		return fmt.Errorf("拒绝内网/保留地址 %s", ip)
	case ip.IsPrivate():
		return fmt.Errorf("拒绝私有地址 %s", ip)
	case ip.Is4() && netip.MustParsePrefix("100.64.0.0/10").Contains(ip):
		return fmt.Errorf("拒绝 CGNAT 地址 %s", ip)
	case ip.Is4() && netip.MustParsePrefix("192.0.0.0/24").Contains(ip):
		return fmt.Errorf("拒绝保留地址 %s", ip)
	}
	return nil
}

// crawlNormalizeURL 计算去重键：scheme/host 小写、去默认端口与 fragment、
// 去追踪参数、query 按名排序。展示仍用源原样 URL。
func crawlNormalizeURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	if !u.IsAbs() || u.Hostname() == "" {
		return "", fmt.Errorf("非绝对地址")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if p := u.Port(); p != "" {
		if !((u.Scheme == "http" && p == "80") || (u.Scheme == "https" && p == "443")) {
			host = net.JoinHostPort(host, p)
		}
	}
	u.Host = host

	q := u.Query()
	for k := range q {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "utm_") {
			q.Del(k)
			continue
		}
		if _, ok := crawlTrackingParams[lk]; ok {
			q.Del(k)
		}
	}
	u.RawQuery = q.Encode()
	u.Fragment = ""
	u.RawFragment = ""
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String(), nil
}

// crawlSocialSuffixes 是「内容落在别人的社交帖里」的域名后缀。
var crawlSocialSuffixes = []string{
	".x.com", ".twitter.com", ".t.co", ".facebook.com",
	".instagram.com", ".threads.net", ".tiktok.com",
}

// crawlIsSocialPost 判断条目链接是否指向社交平台上的帖子（而非一篇博文）。
func crawlIsSocialPost(normalized string) bool {
	u, err := url.Parse(normalized)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	for _, s := range crawlSocialSuffixes {
		if h == s[1:] || strings.HasSuffix(h, s) {
			return true
		}
	}
	return false
}

// crawlItemID 用「源 + guid/normalized_url」派生稳定 id，重复抓取天然幂等。
func crawlItemID(sourceID, guid, normalized string) string {
	key := sourceID + "|" + guid
	if guid == "" {
		key = sourceID + "|" + normalized
	}
	sum := sha256.Sum256([]byte(key))
	return "art_" + hex.EncodeToString(sum[:])[:24]
}

// crawlItemDate 取条目自带的发布时间（published 优先，其次 updated）。
func crawlItemDate(it *gofeed.Item) (time.Time, bool) {
	switch {
	case it.PublishedParsed != nil:
		return it.PublishedParsed.UTC(), true
	case it.UpdatedParsed != nil:
		return it.UpdatedParsed.UTC(), true
	default:
		return time.Time{}, false
	}
}

// crawlDatePlausible：超过 now+72h 的日期基本是假日期，不入库。
func crawlDatePlausible(t, now time.Time) bool {
	return !t.After(now.UTC().Add(72 * time.Hour))
}

// crawlPublishedAt 决定条目的 published_at。
//   - 有日期且不超过 now+72h：用原日期（略微超前的钳到 now，避免「来自未来」的分组）；
//   - 有日期但超窗：丢弃（实测有源整批排在 2027-10，会把首页长期占住）；
//   - 无日期：回落到该 feed 里最新的一条真实日期（见 crawlFetchFeed 的 feedLatest）。
func crawlPublishedAt(it *gofeed.Item, now time.Time, feedLatest time.Time) (time.Time, bool) {
	nowUTC := now.UTC()
	t, ok := crawlItemDate(it)
	if !ok {
		if !feedLatest.IsZero() {
			return feedLatest.UTC(), true
		}
		return nowUTC, true
	}
	if !crawlDatePlausible(t, nowUTC) {
		return time.Time{}, false
	}
	if t.After(nowUTC) {
		return nowUTC, true
	}
	return t, true
}

func crawlFirstAuthor(it *gofeed.Item) string {
	if it.Author != nil && strings.TrimSpace(it.Author.Name) != "" {
		return it.Author.Name
	}
	if len(it.Authors) > 0 && it.Authors[0] != nil {
		return it.Authors[0].Name
	}
	return ""
}

func crawlTags(cats []string) []string {
	out := make([]string, 0, maxTagsPerItem)
	seen := map[string]struct{}{}
	for _, c := range cats {
		t := crawlClip(strings.TrimSpace(c), maxTagLen)
		if t == "" {
			continue
		}
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
		if len(out) >= maxTagsPerItem {
			break
		}
	}
	return out
}

func crawlLooksURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// crawlPlainText 去掉 HTML 标签与压缩空白，摘要只留可读文本。
func crawlPlainText(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	inTag := false
	for _, r := range s {
		switch {
		case r == '<':
			inTag = true
		case r == '>':
			inTag = false
			b.WriteRune(' ')
		case inTag:
			// 丢弃标签内容
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// crawlClip 按字符数截断，避免中文被截成半个字节。
func crawlClip(s string, n int) string {
	if s == "" {
		return ""
	}
	s = strings.TrimSpace(s)
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return strings.TrimSpace(string(rs[:n]))
}

func crawlShortID() string {
	buf := make([]byte, 8)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return fmt.Sprint(time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func crawlWrite(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
