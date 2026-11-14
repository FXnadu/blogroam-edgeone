package rss

import (
	"html"
	"regexp"
	"strings"
)

// text.go 实现 F-10 §4 的「校验 / 归一」列：
//   - 标题：去首尾空白、去 HTML 标签，不改写原文（E-10-02 判空丢弃）；
//   - 摘要：HTML→纯文本、实体解码、按 F-1.2 截断 200 字（E-10-05）；
//   - 实现只用标准库（html.UnescapeString + 手写标签剥离器），
//     不为摘要再引一个 HTML 解析依赖。
//
// 顺序约定：先剥标签、再解码实体，最后对「解码后又浮现的标签」再剥一次 ——
// 部分源方会把 HTML 转义后塞进 CDATA（&lt;p&gt;…&lt;/p&gt;），一次解实体后
// 摘要里就会出现 <p> 字面量；二次剥离要求匹配到常见 HTML 标签名，避免误伤
// 「a &lt; b」这类正文。前端渲染仍按 X-04 S-10 自行转义，本层只是第一道防线。

// escapedTagRE 匹配常见 HTML 标签，用于识别「源方二次转义」的摘要内容。
// 只认常见标签名（p/b/a/br…），正文里偶尔出现的 <C> 之类不会被误剥。
var escapedTagRE = regexp.MustCompile(`(?i)</?(?:p|div|br|span|a|b|strong|i|em|u|s|ul|ol|li|dl|dt|dd|img|blockquote|h[1-6]|code|pre|table|thead|tbody|tr|td|th|figure|figcaption|hr)\b[^<>]*>`)

// stripTags 剥离 HTML 标签，忽略标签内引号里出现的 '>'。
// 对 <!-- 注释 --> 按"直到下一个 >"处理；feed 摘要里足够可靠。
func stripTags(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inTag, quote := false, byte(0)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case inTag:
			if quote != 0 {
				if ch == quote {
					quote = 0
				}
				continue
			}
			if ch == '"' || ch == '\'' {
				quote = ch
				continue
			}
			if ch == '>' {
				inTag = false
			}
		case ch == '<':
			inTag = true
		default:
			b.WriteByte(ch)
		}
	}
	return b.String()
}

// collapseWhitespace 把连续空白（含 \u00a0 等 Unicode 空白）折叠成单个空格。
func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// htmlToText：剥标签 → 解码实体 →（必要时）再剥标签 → 折叠空白（E-10-05 摘要纯文本化）。
func htmlToText(s string) string {
	if s == "" {
		return ""
	}
	t := html.UnescapeString(stripTags(s))
	if escapedTagRE.MatchString(t) {
		t = html.UnescapeString(stripTags(t))
	}
	return collapseWhitespace(t)
}

// cleanTitle：标题归一（F-10 §4 title 列：去首尾空白、去 HTML 标签）。
func cleanTitle(s string) string {
	return htmlToText(s)
}

// truncateRunes 按字符（rune）数截断，超出的整段丢弃、不加省略号 ——
// F-1.2 的「截断 200 字」按字面执行；中文一字一 rune。
func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := 0
	for i := range s {
		if r == n {
			return s[:i]
		}
		r++
	}
	return s
}

// cleanSummary：E-10-05 全链路 —— 纯文本化 + 截断。
func cleanSummary(s string, maxChars int) string {
	t := htmlToText(s)
	if t == "" {
		return ""
	}
	return truncateRunes(t, maxChars)
}
