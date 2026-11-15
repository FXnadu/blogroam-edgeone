package rss

// icon.go 实现站点图标解析（port.IconResolver）：feed 未声明图标时抓取首页，
// 取 <link rel="apple-touch-icon"> / <link rel="icon"> 等声明；仍无则回落
// 站点根 /favicon.ico（存在与否由前端 onerror 处理）。
//
// 外呼复用 Fetcher 持有的唯一 *Client（F-09 §6），因此 robots、SSRF 白名单、
// 大小上限、重定向策略全部继承；同一博客只在 icon_url 为空时解析一次。

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"blogroam/core/model"
)

// ResolveIcon 解析博客站点图标（port.IconResolver）。
func (f *Fetcher) ResolveIcon(ctx context.Context, s *model.Source) (string, error) {
	home, err := homepageFor(f.client, s)
	if err != nil {
		return "", err
	}
	res, err := f.client.Fetch(ctx, home.String(), Validators{})
	if err != nil {
		// 首页不可达不阻塞抓取：退回 /favicon.ico 让浏览器再试一次。
		f.log.Warn("icon_homepage_fetch_failed", "feature", "F-01",
			"source_id", s.ID.String(), "error_code", Reason(err))
	} else if !res.NotModified {
		if icon := iconLink(home, res.Body, f.client.Guard()); icon != "" {
			return icon, nil
		}
	}
	root := *home
	root.Path, root.RawQuery, root.Fragment = "/favicon.ico", "", ""
	return root.String(), nil
}

// homepageFor 取站点首页：SiteURL 优先，缺失时退回到 feed URL 的 origin
// （仍是同站，不算猜测新域名）。返回值已过 SSRF 白名单。
func homepageFor(client *Client, s *model.Source) (*url.URL, error) {
	raw := strings.TrimSpace(s.SiteURL)
	if raw == "" {
		f, err := url.Parse(strings.TrimSpace(s.FeedURL))
		if err != nil || f.Host == "" {
			return nil, fmt.Errorf("rss: 源 %s 既无 site_url 也无可用 feed_url", s.ID)
		}
		raw = f.Scheme + "://" + f.Host + "/"
	}
	u, err := client.Guard().CheckRawURL(raw)
	if err != nil {
		return nil, fmt.Errorf("rss: 首页 URL 未通过白名单: %w", err)
	}
	return u, nil
}

// iconLink 从首页 HTML 里挑图标地址。优先级：apple-touch-icon（通常为
// 大尺寸正方形，最适合做头像）> icon / shortcut icon > mask-icon。
// 返回绝对 http(s) 地址；没有可用声明时返回空串。图标由访客浏览器加载，
// 故与 feed 声明的图标一致，也要过内网字面量与 HTML 危险字符校验。
func iconLink(base *url.URL, body []byte, guard *Guard) string {
	best, bestScore := "", 0
	for _, tag := range linkTagRE.FindAllString(string(body), -1) {
		attrs := linkAttrs(tag)
		score := 0
		for _, rel := range strings.Fields(strings.ToLower(attrs["rel"])) {
			switch rel {
			case "apple-touch-icon", "apple-touch-icon-precomposed":
				score = 3
			case "icon":
				score = 2
			case "mask-icon":
				if score < 1 {
					score = 1
				}
			}
			if score == 3 {
				break
			}
		}
		href := strings.TrimSpace(attrs["href"])
		if score == 0 || href == "" || score <= bestScore || hasUnsafeURLChars(href) {
			continue
		}
		ref, err := url.Parse(href)
		if err != nil {
			continue
		}
		checked, err := checkedExternalURL(base.ResolveReference(ref).String(), guard)
		if err != nil {
			continue // data: / javascript: / 内网字面量 / 危险字符一律丢弃
		}
		best, bestScore = checked, score
	}
	return best
}

// linkAttrs 解析单个 <link> 标签的属性（小写键、去引号）。
func linkAttrs(tag string) map[string]string {
	attrs := make(map[string]string)
	for _, m := range attrRE.FindAllStringSubmatch(tag, -1) {
		v := strings.Trim(m[2], `"'`)
		attrs[strings.ToLower(m[1])] = strings.TrimSpace(v)
	}
	return attrs
}
