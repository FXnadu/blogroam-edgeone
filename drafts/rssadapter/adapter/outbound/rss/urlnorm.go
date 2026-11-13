package rss

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// urlnorm.go 实现 F-10 §4 的 normalized_url：
//   - 只用于去重（X-02 C-06），展示永远用源原样 url（E-10-12）；
//   - 归一规则：scheme/host 小写、去默认端口、去 fragment、
//     去追踪参数、剩余 query 按参数名排序（两处来源顺序不同也能命中
//     同一唯一键）。
//
// 追踪参数名单是草稿常量（utm_* 前缀 + 常见点击 ID），最终名单需要
// 产品在合并时拍板 —— 名单越短，去重越保守（宁可两条也不误并）。
var trackingParamNames = map[string]struct{}{
	"fbclid":  {},
	"gclid":   {},
	"msclkid": {},
	"spm":     {},
	"scm":     {},
}

func isTrackingParam(key string) bool {
	k := strings.ToLower(key)
	if strings.HasPrefix(k, "utm_") {
		return true
	}
	_, ok := trackingParamNames[k]
	return ok
}

// NormalizeURL 计算去重键（F-10 §4「normalized_url」列）。
// 输入必须是绝对 http/https URL；否则返回错误。
func NormalizeURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("rss: normalized_url 无法解析 %q: %w", raw, err)
	}
	if !u.IsAbs() || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", fmt.Errorf("rss: normalized_url 需要绝对 http(s) 地址，得到 %q", raw)
	}
	u.Scheme = strings.ToLower(u.Scheme)

	// host 小写 + 去默认端口；IPv6 字面量保持方括号。
	host := strings.ToLower(u.Hostname())
	if p := u.Port(); p != "" {
		defaultPort := (u.Scheme == "http" && p == "80") || (u.Scheme == "https" && p == "443")
		if !defaultPort {
			host = net.JoinHostPort(host, p)
		}
	}
	u.Host = host

	// 去追踪参数（E-10-12：只影响去重键，展示 URL 原样）。
	q := u.Query()
	for k := range q {
		if isTrackingParam(k) {
			delete(q, k)
		}
	}
	// url.Values.Encode 按参数名排序后重新编码，天然确定序。
	u.RawQuery = q.Encode()

	u.Fragment = ""
	u.RawFragment = ""
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String(), nil
}

// validateArticleURL 校验条目 URL（F-10 §5 决策顺序第一关，E-10-03）：
// 绝对 http/https + host 非空；host 是内网 IP 字面量时拒绝。
func validateArticleURL(raw string, guard *Guard) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("rss: 条目 URL 无法解析: %w", err)
	}
	if !u.IsAbs() || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("rss: 条目 URL 非绝对 http(s) 地址: %q", raw)
	}
	if guard != nil {
		if err := guard.CheckHostLiteral(u.Hostname()); err != nil {
			return err
		}
	}
	return nil
}
