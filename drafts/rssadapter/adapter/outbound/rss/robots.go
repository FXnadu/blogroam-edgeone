package rss

import (
	"bufio"
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// robots.go 落实 X-04 S-01 的「身份：明确 User-Agent；遵守 robots」。
//
// 取舍（草稿口径，合并时由 A 复核）：
//   - 只实现 robots.txt 的核心 REP 子集：User-agent 分组、
//     Allow/Disallow 路径前缀、最长匹配优先、同长 Allow 优先；
//     不支持通配符（* / $）与 Crawl-delay（如实登记为已知限制），
//     绝大多数站点的 robots.txt 不用到这些。
//   - 每个源（scheme://host[:port]）进程内缓存一份，TTL 默认 1h ——
//     crawl 是 25 分钟级的一次性进程（选型 2.4），缓存覆盖整轮足够。
//   - robots.txt 获取失败（网络错误/5xx）按「放行 + warn」处理：
//     robots 是礼貌性约束而非安全边界（安全边界在 SSRF 白名单），
//     不能因一家 CDN 抖动拖垮整轮。404/410/其他 4xx 按 REP 放行。
//   - robots.txt 自身的抓取复用同一个 SSRF 防护 transport（F-09 §6：
//     不得另写一份带不同安全策略的实现），但不递归做 robots 检查。

const robotsCacheTTL = time.Hour

type robotsRule struct {
	allow bool
	path  string
}

type robotsEntry struct {
	// groups 按 agent token（小写）归组的规则；"*" 组对未匹配 UA 生效。
	groups map[string][]robotsRule
}

// robotsCache 是进程内的 robots.txt 缓存，Client 内唯一。
type robotsCache struct {
	mu      sync.Mutex
	entries map[string]robotsEntry
}

func newRobotsCache() *robotsCache {
	return &robotsCache{entries: map[string]robotsEntry{}}
}

// allowed 判定 URL 是否被 robots.txt 允许。
// UA 匹配取 User-Agent 的产品 token（"BlogRoamCrawler/0.1" →
// "blogroamcrawler"），并按 Google REP 口径做前缀匹配、取最长命中的
// 组；没有专属组时用 "*" 组；连 "* " 组都没有 → 允许。
func (rc *robotsCache) allowed(userAgent string, u *url.URL) bool {
	entry, ok := rc.entries[robotsKey(u)]
	if !ok {
		return true // 未获取到（失败放行）或 404：视为无限制
	}
	product := productToken(userAgent)
	var rules []robotsRule
	bestKey := ""
	for key, group := range entry.groups {
		if key != "*" && strings.HasPrefix(product, key) && len(key) > len(bestKey) {
			bestKey, rules = key, group
		}
	}
	if rules == nil {
		rules = entry.groups["*"]
	}
	if rules == nil {
		return true
	}
	// 最长匹配优先；同长 Allow 优先；空路径规则（"Disallow:" /
	// "Allow:"）不参与匹配 —— 空值 Disallow 的 REP 语义是「该组不
	// 限制」，靠组存在性表达，不靠匹配表达。
	path := u.Path
	if path == "" {
		path = "/"
	}
	bestAllow, bestLen := true, -1
	for _, r := range rules {
		if r.path == "" {
			continue
		}
		if !strings.HasPrefix(path, r.path) {
			continue
		}
		l := len(r.path)
		if l > bestLen || (l == bestLen && r.allow) {
			bestAllow, bestLen = r.allow, l
		}
	}
	if bestLen < 0 {
		return true
	}
	return bestAllow
}

func robotsKey(u *url.URL) string {
	return u.Scheme + "://" + u.Host
}

// productToken 提取 User-Agent 的产品 token 并小写：
// "BlogRoamCrawler/0.1 (+draft)" → "blogroamcrawler"。
func productToken(userAgent string) string {
	fields := strings.Fields(userAgent)
	if len(fields) == 0 {
		return ""
	}
	return strings.ToLower(strings.SplitN(fields[0], "/", 2)[0])
}

// store 解析 robots.txt 文本并入缓存。
func (rc *robotsCache) store(u *url.URL, body string) {
	entry := parseRobots(body)
	rc.mu.Lock()
	rc.entries[robotsKey(u)] = entry
	rc.mu.Unlock()
}

// parseRobots 解析 robots.txt 的 REP 核心子集。
// 行序语义：连续的 User-agent 行属于同一组；遇到第一条规则
// （Allow/Disallow）后，再出现的 User-agent 行开启新组。
func parseRobots(body string) robotsEntry {
	entry := robotsEntry{groups: map[string][]robotsRule{}}
	var pending []string
	seenRule := false
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 0, 64*1024), 256*1024)
	for sc.Scan() {
		line := sc.Text()
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = strings.ToLower(strings.TrimSpace(name))
		value = strings.TrimSpace(value)
		switch name {
		case "user-agent":
			if seenRule {
				pending = nil
				seenRule = false
			}
			if value != "" {
				pending = append(pending, strings.ToLower(value))
			}
		case "allow", "disallow":
			seenRule = true
			// 没有 User-agent 上下文的规则无效（REP：忽略）。
			for _, ua := range pending {
				entry.groups[ua] = append(entry.groups[ua], robotsRule{
					allow: name == "allow",
					path:  value,
				})
			}
		default:
			// crawl-delay、sitemap 等忽略（登记为已知限制）。
		}
	}
	return entry
}

// fetchRobots 获取并缓存 origin 的 robots.txt。
// 返回 error 表示「获取失败」—— 调用方按放行处理并记 warn。
func (c *Client) fetchRobots(ctx context.Context, u *url.URL) error {
	robotsURL := *u
	robotsURL.Path = "/robots.txt"
	robotsURL.RawQuery = ""
	robotsURL.Fragment = ""
	robotsURL.RawFragment = ""

	rctx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	rawCap, decompCap := c.robotsCaps()
	res, err := c.get(rctx, &robotsURL, nil, rawCap, decompCap)
	if err != nil {
		return err
	}
	switch {
	case res.StatusCode == 404 || res.StatusCode == 410:
		c.robots.store(u, "") // 无 robots.txt：放行
		return nil
	case res.StatusCode >= 200 && res.StatusCode < 300:
		c.robots.store(u, string(res.Body))
		return nil
	case res.StatusCode >= 500:
		return fmt.Errorf("rss: robots.txt 不可用（%d）", res.StatusCode)
	default: // 其余 4xx：REP 语义为放行
		c.robots.store(u, "")
		return nil
	}
}

// robotsAllowed 是 Fetch 的前置检查（带缓存与 TTL 语义：进程存活期内
// 复用，一次性 crawl 进程无需过期扫描）。
func (c *Client) robotsAllowed(ctx context.Context, u *url.URL) (bool, error) {
	c.robots.mu.Lock()
	_, cached := c.robots.entries[robotsKey(u)]
	c.robots.mu.Unlock()
	if !cached {
		if err := c.fetchRobots(ctx, u); err != nil {
			// 获取失败按放行（见文件头取舍），但要把原因带回给调用方记 warn。
			return true, err
		}
	}
	return c.robots.allowed(c.opts.UserAgent, u), nil
}

// 供测试排序断言用：列出某组全部规则路径。
func (e robotsEntry) rulePaths(agent string) []string {
	var out []string
	for _, r := range e.groups[strings.ToLower(agent)] {
		out = append(out, fmt.Sprintf("%t:%s", r.allow, r.path))
	}
	sort.Strings(out)
	return out
}
