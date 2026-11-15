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

// hasUnsafeURLChars 判断 URL 里有没有会破坏 HTML 文本/属性上下文的字符。
// 合法 URL 中这些字符本就应百分号编码（或根本不会出现），出现明文即视为
// 不可信输入：例如 https://x/" onmouseover="... 会让下游 href="${url}"
// 的引号越界，注入任意事件属性（X-04 S-05）。
func hasUnsafeURLChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || strings.ContainsRune("\"'<>\\` ", r) {
			return true
		}
	}
	return false
}

// checkedExternalURL 校验并原样返回可安全展示的绝对 http(s) URL。
// 按 E-10-12「展示永远用源原样 url」，这里不做大小写/端口/参数归一化，
// 只拒绝：非 http(s)、host 为空、内网 IP 字面量（guard 非 nil 时）、
// 以及未编码的 HTML 危险字符。调用方拿到错误时应丢弃该值而非改写它。
func checkedExternalURL(raw string, guard *Guard) (string, error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("rss: URL 无法解析: %w", err)
	}
	if !u.IsAbs() || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", fmt.Errorf("rss: URL 非绝对 http(s) 地址: %q", raw)
	}
	if hasUnsafeURLChars(trimmed) {
		return "", fmt.Errorf("rss: URL 含未编码的 HTML 危险字符: %q", raw)
	}
	if guard != nil {
		if err := guard.CheckHostLiteral(u.Hostname()); err != nil {
			return "", err
		}
	}
	return trimmed, nil
}

// validateItemURL 校验条目 URL（F-10 §5 决策顺序第一关，E-10-03）：
// 绝对 http/https + host 非空 + 无 HTML 危险字符；host 是内网 IP
// 字面量时拒绝。保留单返回值签名供既有测试调用；解析层用
// checkedExternalURL 拿回校验过的原样 URL。
func validateItemURL(raw string, guard *Guard) error {
	_, err := checkedExternalURL(raw, guard)
	return err
}
