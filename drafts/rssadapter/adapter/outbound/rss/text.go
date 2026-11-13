package rss

import (
	"html"
	"strings"
)

// text.go 实现 F-10 §4 的「校验 / 归一」列：
//   - 标题：去首尾空白、去 HTML 标签，不改写原文（E-10-02 判空丢弃）；
//   - 摘要：HTML→纯文本、实体解码、按 F-1.2 截断 200 字（E-10-05）；
//   - 实现只用标准库（html.UnescapeString + 手写标签剥离器），
//     不为摘要再引一个 HTML 解析依赖。
//
// 顺序约定：先剥标签、再解码实体 —— 这样被源方转义过的标签
// （&lt;b&gt;）会保留为可见文本而非被二次剥掉；前端渲染仍按
// X-04 S-10 自行转义，本层纯文本只是第一道防线。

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

// htmlToText：剥标签 → 解码实体 → 折叠空白（E-10-05 摘要纯文本化）。
func htmlToText(s string) string {
	if s == "" {
		return ""
	}
	return collapseWhitespace(html.UnescapeString(stripTags(s)))
}

// cleanTitle：标题归一（F-10 §4 title 列：去首尾空白、去 HTML 标签）。
func cleanTitle(s string) string {
	if s == "" {
		return ""
	}
	return collapseWhitespace(html.UnescapeString(stripTags(s)))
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
