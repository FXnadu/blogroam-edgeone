package rss

// discovery.go 实现 T-2.13 的自动重新发现（F-07 F-6.3）与 feed 即时验证
// （F-07 E-07-02/E-07-03、F-06 F-5.2）。
//
// 安全边界（X-04 S-01 / Q-11）：
//   - 所有外呼复用 Fetcher 持有的唯一 *Client，不另写一份不同策略的实现
//     （F-09 §6）；因此 robots、大小上限、重定向逐跳白名单、UA 全部继承；
//   - 候选只从「首页 <link rel=alternate>」与「同站常见路径」产生，
//     且与首页 host 严格相同，绝不猜测新域名；
//   - 每个候选在交给 health 用例验证前都先过 Guard.CheckRawURL，
//     被拉去内网 / 元数据地址的可能性在生成阶段就被掐断。

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strings"

	"blogroam/core/model"
	"blogroam/core/port"
)

// 常见 feed 路径（F-07 F-6.3 给定的三个，不多猜）。
var commonFeedPaths = []string{"/feed", "/rss", "/atom.xml"}

// defaultMaxCandidates 控制单轮自动发现的外呼上限（每个候选都会被
// VerifyFeed 实际抓一次，防止首页 link 过多拖垮 25min 轮次预算）。
const defaultMaxCandidates = 12

// Discoverer 是 health.FeedDiscoverer 的 rss 适配器实现。
// 只能通过 Fetcher.Discoverer() 构造，保证与抓取共用同一个 Client。
type Discoverer struct {
	client        *Client
	log           *slog.Logger
	maxCandidates int
}

// Discoverer 返回与本 Fetcher 共用外呼客户端的自动发现器（T-2.13）。
func (f *Fetcher) Discoverer() *Discoverer {
	n := defaultMaxCandidates
	return &Discoverer{client: f.client, log: f.log, maxCandidates: n}
}

// Candidates 按 homepage_link 优先、common_path 兜底的顺序返回候选。
// 首页不可达不是错误：仍返回同站常见路径，让 health 用例继续探测
// （E-07-06：探测失败保持 abnormal，不猜测新域名）。
func (d *Discoverer) Candidates(ctx context.Context, s *model.Source) ([]port.FeedCandidate, error) {
	if s == nil {
		return nil, fmt.Errorf("rss: 自动发现缺少源信息")
	}
	home, err := d.homepageOf(s)
	if err != nil {
		return nil, err
	}

	out := make([]port.FeedCandidate, 0, 8)
	seen := make(map[string]struct{})
	add := func(raw, from string) {
		if len(out) >= d.maxCandidates {
			return
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		u, perr := url.Parse(raw)
		if perr != nil || !strings.EqualFold(u.Host, home.Host) {
			return // Q-11：不跨站、不猜新域名
		}
		u.Fragment = ""
		clean := u.String()
		if _, dup := seen[clean]; dup {
			return
		}
		// 白名单在候选生成阶段就过一遍；验证阶段 VerifyFeed 会再过一次，
		// 防止调用方绕过 Candidates 直接传任意 URL。
		if _, gerr := d.client.Guard().CheckRawURL(clean); gerr != nil {
			d.log.Warn("feed_candidate_blocked", "feature", "F-07",
				"url", clean, "error_code", Reason(gerr))
			return
		}
		seen[clean] = struct{}{}
		out = append(out, port.FeedCandidate{URL: clean, From: from})
	}

	// 1) 首页 <link rel="alternate">（homepage_link 优先）。
	if res, ferr := d.client.Fetch(ctx, home.String(), Validators{}); ferr == nil && !res.NotModified {
		for _, href := range alternateLinks(res.Body) {
			if abs, rerr := resolveLink(home, href); rerr == nil {
				add(abs, "homepage_link")
			}
		}
	} else if ferr != nil {
		d.log.Warn("feed_homepage_fetch_failed", "feature", "F-07",
			"source_id", s.ID.String(), "error_code", Reason(ferr))
	}

	// 2) 同站常见路径（common_path 兜底）。
	root := *home
	root.Path, root.RawQuery, root.Fragment = "", "", ""
	for _, p := range commonFeedPaths {
		root.Path = p
		add(root.String(), "common_path")
	}
	return out, nil
}

// VerifyFeed 即时验证一个 feed：能解析且至少 1 篇有效条目才算通过
// （F-07 E-07-05 / F-06 F-5.2「至少 1 篇」）。
func (d *Discoverer) VerifyFeed(ctx context.Context, feedURL string) (bool, error) {
	raw := strings.TrimSpace(feedURL)
	if raw == "" {
		return false, fmt.Errorf("rss: feed URL 为空")
	}
	if _, err := d.client.Guard().CheckRawURL(raw); err != nil {
		return false, err
	}
	res, err := d.client.Fetch(ctx, raw, Validators{})
	if err != nil {
		return false, err
	}
	if res.NotModified {
		// 未带验证器的验证请求不该收到 304；无法确认有条目，判不通过。
		return false, nil
	}
	pr, err := Parse(res.Body, ParseOptions{Guard: d.client.Guard()})
	if err != nil {
		return false, err
	}
	return len(pr.Items) > 0, nil
}

// homepageOf 取首页：SiteURL 优先；缺失时退回到 feed URL 的 origin
// （仍是同站，不算猜测新域名）。返回值已过白名单。
func (d *Discoverer) homepageOf(s *model.Source) (*url.URL, error) {
	raw := strings.TrimSpace(s.SiteURL)
	if raw == "" {
		f, err := url.Parse(strings.TrimSpace(s.FeedURL))
		if err != nil || f.Host == "" {
			return nil, fmt.Errorf("rss: 源 %s 既无 site_url 也无可用 feed_url", s.ID)
		}
		raw = f.Scheme + "://" + f.Host + "/"
	}
	u, err := d.client.Guard().CheckRawURL(raw)
	if err != nil {
		return nil, fmt.Errorf("rss: 首页 URL 未通过白名单: %w", err)
	}
	return u, nil
}

// resolveLink 把 href（可为相对路径 / 协议相对 URL）解析成绝对地址；
// 由 Candidates 的 add() 再做同站判定。
func resolveLink(base *url.URL, href string) (string, error) {
	ref, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return "", err
	}
	return base.ResolveReference(ref).String(), nil
}

var (
	linkTagRE = regexp.MustCompile(`(?is)<link\b[^>]*>`)
	attrRE    = regexp.MustCompile(`(?is)([a-zA-Z_:][-a-zA-Z0-9_:.]*)\s*=\s*("[^"]*"|'[^']*'|[^\s"'>]+)`)
)

// alternateLinks 从首页 HTML 里挑出 feed 型 <link rel="alternate"> 的 href。
// 标准库没有 HTML 解析器，这里用「标签 + 属性」两段正则做轻量扫描：
// 大小写不敏感、兼容单双引号与无引号值，只吃 <link> 标签，不执行任何脚本。
func alternateLinks(body []byte) []string {
	out := make([]string, 0, 2)
	for _, tag := range linkTagRE.FindAllString(string(body), -1) {
		attrs := make(map[string]string)
		for _, m := range attrRE.FindAllStringSubmatch(tag, -1) {
			v := strings.Trim(m[2], `"'`)
			attrs[strings.ToLower(m[1])] = strings.TrimSpace(v)
		}
		rel := strings.Fields(strings.ToLower(attrs["rel"]))
		isAlternate := false
		for _, r := range rel {
			if r == "alternate" {
				isAlternate = true
				break
			}
		}
		if !isAlternate {
			continue
		}
		typ := strings.ToLower(attrs["type"])
		if strings.Contains(typ, "text/html") {
			continue // 多语言 / AMP 版首页，不是 feed
		}
		if typ != "" && !strings.Contains(typ, "rss") && !strings.Contains(typ, "atom") &&
			!strings.Contains(typ, "json") && !strings.Contains(typ, "xml") {
			continue
		}
		if href := attrs["href"]; href != "" {
			out = append(out, href)
		}
	}
	return out
}
