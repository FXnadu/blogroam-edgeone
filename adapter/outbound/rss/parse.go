package rss

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	gofeed "github.com/mmcdole/gofeed"
	feedatom "github.com/mmcdole/gofeed/atom"
	feedjson "github.com/mmcdole/gofeed/json"
	feedrss "github.com/mmcdole/gofeed/rss"
)

// parse.go 实现 T-2.6：gofeed universal parser → 结构化文章元数据。
//
// 字段映射严格按 F-10 §4 的映射表执行（选型 2.2：只用 universal
// parser，不用 specialized parser）。为了拿到翻译层丢掉的格式细节，
// Parser 开启 KeepOriginalFeed（gofeed v1.5.0）：
//   - Atom <content> 仅当 type=text 时可作摘要（universal 丢掉了 type）；
//   - JSON Feed 的 content_text / external_url（universal 会把
//     content_text 混进 Content）；
//   - Atom category 取 @term（universal 偏好 label）；
//   - RSS guid @isPermalink 可作链接回退。
//
// 入库决策顺序按 F-10 §5：丢弃无有效 url → 丢弃无 title →
// 计算 guid/normalized_url →（正式系统里）GUID 唯一约束 →
// normalized_url 唯一约束 → INSERT。前两步与去重键计算在本层，
// UPSERT 属 T-2.8 的 sqlite adapter，不在本草稿范围。

// ErrParseFeed 表示响应体无法解析成 feed（E-10-01：gofeed
// best-effort 之后仍然失败）。
var ErrParseFeed = errors.New("rss: feed 解析失败（E-10-01）")

// ErrNoValidItems 表示解析成功但 0 篇有效条目（E-10-13：空 feed
// 不能算健康，交 F-07/F-09 计一次失败）。
var ErrNoValidItems = errors.New("rss: 解析出 0 篇有效条目（E-10-13）")

// 条目丢弃原因枚举（F-10 §8）。
const (
	DropNoURL        = "no_url"               // E-10-03：URL 缺失
	DropInvalidURL   = "invalid_url"          // E-10-03：URL 非绝对 http(s)
	DropIntranetURL  = "intranet_url"         // E-10-03：URL 指向内网（字面量 IP）
	DropNoTitle      = "no_title"             // E-10-02：标题为空/纯空白
	DropNormalizeURL = "url_normalize_failed" // 防御性：归一化失败（前面已校验，理论不可达）
)

// DefaultSummaryMaxChars 是摘要截断长度（需求 F-1.2 = 200 字；
// X-05 §1.2 键 SUMMARY_MAX_CHARS）。
const DefaultSummaryMaxChars = 200

// Item 是一条结构化文章元数据（字段对齐 X-02 §1.1 items 列）。
// 合并时映射到 core/model.Item：URL 存源原样（展示），NormalizedURL
// 只做去重键（E-10-12），正文任何字段都不存在（需求 4.5）。
type Item struct {
	GUID          string    `json:"guid,omitempty"`
	URL           string    `json:"url"`
	NormalizedURL string    `json:"normalized_url"`
	Title         string    `json:"title"`
	Author        string    `json:"author,omitempty"`
	PublishedAt   time.Time `json:"published_at"`
	// PublishedFrom 是发布时间兜底原因（E-10-04；空 = published 正常）。
	PublishedFrom string `json:"published_from,omitempty"`
	// Summary 是纯文本摘要（E-10-05：去标签、实体解码、截断）。
	Summary string `json:"summary,omitempty"`
	// Tags 原样、条目内去重、不归一（F-2.5 / UC-10-06）。
	Tags []string `json:"tags,omitempty"`
}

// DroppedItem 记录一条被丢弃的条目与原因（F-10 §8 的 warn 载荷）。
type DroppedItem struct {
	Index  int    `json:"index"`
	GUID   string `json:"guid,omitempty"`
	Title  string `json:"title,omitempty"`
	Reason string `json:"reason"`
}

// FeedInfo 是 feed 级元数据（F-03 博客目录的基础信息来源）。
type FeedInfo struct {
	Format      string     `json:"format"` // rss / atom / json
	FeedVersion string     `json:"feed_version,omitempty"`
	Title       string     `json:"title,omitempty"`
	SiteURL     string     `json:"site_url,omitempty"` // 博客首页（feed link / home_page_url）
	FeedURL     string     `json:"feed_url,omitempty"` // rel=self / feed_url
	IconURL     string     `json:"icon_url,omitempty"` // 站点图标（channel image / Atom logo / JSON Feed icon）
	UpdatedAt   *time.Time `json:"updated_at,omitempty"`
}

// ParseResult 是一次解析的全部产物。
type ParseResult struct {
	Feed    FeedInfo      `json:"feed"`
	Items   []Item        `json:"items"`
	Dropped []DroppedItem `json:"dropped,omitempty"`
}

// ParseOptions 控制解析行为（参数默认值全部回溯总纲，见 doc.go）。
type ParseOptions struct {
	// SummaryMaxChars：默认 200（需求 F-1.2）。
	SummaryMaxChars int
	// Now：兜底时间（first_seen 语义）；零值取当前时间。
	Now time.Time
	// FutureTolerance：未来时间容忍窗口，默认 24h（X-05）。
	FutureTolerance time.Duration
	// Guard：用于条目 URL 的内网字面量检查（E-10-03）；nil 则跳过
	// 该检查（只做格式校验）。
	Guard *Guard
}

// Parse 把 feed 字节流解析成结构化文章。混合格式（RSS 0.9x–2.0 /
// Atom 0.3/1.0 / JSON Feed 1.x）由 gofeed universal parser 统一处理。
func Parse(data []byte, opt ParseOptions) (*ParseResult, error) {
	if opt.SummaryMaxChars <= 0 {
		opt.SummaryMaxChars = DefaultSummaryMaxChars
	}
	if opt.Now.IsZero() {
		opt.Now = time.Now().UTC()
	}
	if opt.FutureTolerance <= 0 {
		opt.FutureTolerance = DefaultFutureTolerance
	}

	fp := gofeed.NewParser()
	fp.KeepOriginalFeed = true
	// 关掉 RSS 翻译层的 HTML 扫图回退（gofeed v1.5.0）：本项目不消费
	// 条目图片，省掉每条目一次完整 HTML 解析的 CPU/内存
	// （F-09 §9：解析峰值受 unit 内存上限约束）。
	fp.RSSTranslator = &gofeed.DefaultRSSTranslator{DisableContentImageScan: true}

	feed, err := fp.Parse(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrParseFeed, err)
	}

	var (
		atomFeed *feedatom.Feed
		jsonFeed *feedjson.Feed
		rssFeed  *feedrss.Feed
	)
	switch orig := feed.OriginalFeed().(type) {
	case *feedatom.Feed:
		atomFeed = orig
	case *feedjson.Feed:
		jsonFeed = orig
	case *feedrss.Feed:
		rssFeed = orig
	}

	res := &ParseResult{
		Feed: FeedInfo{
			Format:      feed.FeedType,
			FeedVersion: feed.FeedVersion,
			Title:       cleanTitle(feed.Title),
			SiteURL:     strings.TrimSpace(feed.Link),
			FeedURL:     strings.TrimSpace(feed.FeedLink),
			IconURL:     feedIconURL(feed, opt.Guard),
			UpdatedAt:   feed.UpdatedParsed,
		},
		Items: make([]Item, 0, len(feed.Items)),
	}

	for i, it := range feed.Items {
		art, dropped := mapItem(feed, atomFeed, rssFeed, jsonFeed, i, it, opt)
		if dropped != nil {
			res.Dropped = append(res.Dropped, *dropped)
			continue
		}
		res.Items = append(res.Items, *art)
	}
	if len(res.Items) == 0 {
		return res, ErrNoValidItems
	}
	return res, nil
}

// feedIconURL 取 feed 级站点图标：RSS channel image / Atom logo 或 icon /
// JSON Feed icon（gofeed 统一映射到 Feed.Image）。相对地址按站点首页解析；
// 非 http(s) 一律丢弃（该地址会交给浏览器加载）。
//
// 该 URL 由**访客浏览器**加载而非服务端抓取，因此除了协议白名单，还必须
// 过 checkedExternalURL：拒绝内网 IP 字面量（否则可被用来探测云元数据 /
// 访客内网）与未编码的引号（否则会在 img src="${...}" 上越界注入属性）。
func feedIconURL(feed *gofeed.Feed, guard *Guard) string {
	if feed == nil || feed.Image == nil {
		return ""
	}
	raw := strings.TrimSpace(feed.Image.URL)
	// 先看原始字符串：url.URL.String() 会把 path 里的引号/空格百分号编码，
	// 看似「变干净」了，但我们不想悄悄改写外部输入，一律直接丢弃。
	if raw == "" || hasUnsafeURLChars(raw) {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	var abs string
	if u.IsAbs() {
		abs = u.String()
	} else {
		base := strings.TrimSpace(feed.Link)
		if base == "" {
			base = strings.TrimSpace(feed.FeedLink)
		}
		b, err := url.Parse(base)
		if err != nil || b.Scheme == "" {
			return ""
		}
		abs = b.ResolveReference(u).String()
	}
	checked, err := checkedExternalURL(abs, guard)
	if err != nil {
		return ""
	}
	return checked
}

// mapItem 按 F-10 §5 的决策顺序映射单条条目。
func mapItem(
	feed *gofeed.Feed,
	atomFeed *feedatom.Feed,
	rssFeed *feedrss.Feed,
	jsonFeed *feedjson.Feed,
	i int,
	it *gofeed.Item,
	opt ParseOptions,
) (*Item, *DroppedItem) {
	drop := func(reason string) *DroppedItem {
		return &DroppedItem{Index: i, GUID: strings.TrimSpace(it.GUID), Title: cleanTitle(it.Title), Reason: reason}
	}

	// 1. 丢弃无有效 url 的条目（E-10-03）。
	rawURL := itemURL(atomFeed, rssFeed, jsonFeed, i, it)
	if strings.TrimSpace(rawURL) == "" {
		return nil, drop(DropNoURL)
	}
	// 拿回校验过的原样 URL：既满足 E-10-12「展示用源原样」，又保证它
	// 不含可越界注入 HTML 属性的字符（详见 checkedExternalURL）。
	safeURL, err := checkedExternalURL(rawURL, opt.Guard)
	if err != nil {
		var b *BlockedError
		if errors.As(err, &b) {
			return nil, drop(DropIntranetURL)
		}
		return nil, drop(DropInvalidURL)
	}

	// 2. 丢弃无 title 的条目（E-10-02）。
	title := cleanTitle(it.Title)
	if title == "" {
		return nil, drop(DropNoTitle)
	}

	// 3. 计算 guid / normalized_url。
	norm, err := NormalizeURL(safeURL)
	if err != nil {
		return nil, drop(DropNormalizeURL)
	}

	published, updated := itemPublishedUpdated(atomFeed, jsonFeed, i, it)
	pubAt, pubFrom := ResolvePublished(published, updated, opt.Now, opt.FutureTolerance)

	return &Item{
		GUID:          strings.TrimSpace(it.GUID),
		URL:           safeURL,
		NormalizedURL: norm,
		Title:         title,
		Author:        itemAuthor(feed, it),
		PublishedAt:   pubAt,
		PublishedFrom: pubFrom,
		Summary:       cleanSummary(itemSummary(atomFeed, jsonFeed, i, it), opt.SummaryMaxChars),
		Tags:          normalizeTags(itemTags(atomFeed, i, it)),
	}, nil
}

// itemURL 取原文链接（F-10 §4「url」行）：
// RSS <link> / Atom <link rel=alternate> / JSON url 或 external_url。
func itemURL(atomFeed *feedatom.Feed, rssFeed *feedrss.Feed, jsonFeed *feedjson.Feed, i int, it *gofeed.Item) string {
	if jsonFeed != nil && i < len(jsonFeed.Items) {
		ji := jsonFeed.Items[i]
		if u := strings.TrimSpace(ji.URL); u != "" {
			return u
		}
		if u := strings.TrimSpace(ji.ExternalURL); u != "" {
			return u
		}
	}
	if l := strings.TrimSpace(it.Link); l != "" {
		return l
	}
	for _, l := range it.Links {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	// RSS：链接缺失时回退 isPermalink 的 GUID（RSS 2.0 缺省即 permalink）。
	if rssFeed != nil && i < len(rssFeed.Items) {
		ri := rssFeed.Items[i]
		if ri.GUID != nil && ri.GUID.IsPermalink != "false" {
			if v := strings.TrimSpace(ri.GUID.Value); v != "" {
				return v
			}
		}
	}
	return ""
}

// itemSummary 取源自带摘要（F-10 §4「summary」行；content_html /
// content:encoded 一律不取 —— 需求 4.5 不缓存正文）：
//   - RSS：<description>（gofeed 已聚合 dc:description / itunes:summary）；
//   - Atom：<summary>；仅当 <content type=text>（含缺省类型）时回退；
//   - JSON Feed：summary / content_text。
func itemSummary(atomFeed *feedatom.Feed, jsonFeed *feedjson.Feed, i int, it *gofeed.Item) string {
	if jsonFeed != nil && i < len(jsonFeed.Items) {
		ji := jsonFeed.Items[i]
		if s := strings.TrimSpace(ji.Summary); s != "" {
			return s
		}
		return ji.ContentText
	}
	if atomFeed != nil && i < len(atomFeed.Entries) {
		if s := strings.TrimSpace(it.Description); s != "" {
			return s
		}
		e := atomFeed.Entries[i]
		if e.Content != nil {
			switch strings.ToLower(strings.TrimSpace(e.Content.Type)) {
			case "", "text": // RFC 4287：缺省 type 即 text
				return e.Content.Value
			}
		}
		return ""
	}
	return it.Description
}

// itemTags 取文章自带 tag（F-10 §4「tags[]」行）：
// RSS <category> / Atom <category @term> / JSON tags[]。
func itemTags(atomFeed *feedatom.Feed, i int, it *gofeed.Item) []string {
	if atomFeed != nil && i < len(atomFeed.Entries) {
		e := atomFeed.Entries[i]
		out := make([]string, 0, len(e.Categories))
		for _, c := range e.Categories {
			if c.Term != "" {
				out = append(out, c.Term)
			} else if c.Label != "" {
				out = append(out, c.Label)
			}
		}
		return out
	}
	return it.Categories
}

// itemPublishedUpdated 取原始的 published/updated 时间。
// Atom 特意绕过 gofeed 翻译层（它会把 published 回落成 updated，
// 原始字段才能区分兜底原因，E-10-04 的 warn 需要）。
func itemPublishedUpdated(atomFeed *feedatom.Feed, jsonFeed *feedjson.Feed, i int, it *gofeed.Item) (time.Time, time.Time) {
	if atomFeed != nil && i < len(atomFeed.Entries) {
		e := atomFeed.Entries[i]
		return derefTime(e.PublishedParsed), derefTime(e.UpdatedParsed)
	}
	// RSS / JSON 的 universal 字段没有翻译层合并，语义即原始。
	return derefTime(it.PublishedParsed), derefTime(it.UpdatedParsed)
}

// itemAuthor：条目作者 → feed 作者（F-10 §4「author」行；空值回落
// blog_name 是 F-01 展示层的职责，本层保持可空）。
func itemAuthor(feed *gofeed.Feed, it *gofeed.Item) string {
	if n := personName(it.Author); n != "" {
		return n
	}
	for _, p := range it.Authors {
		if n := personName(p); n != "" {
			return n
		}
	}
	if n := personName(feed.Author); n != "" {
		return n
	}
	for _, p := range feed.Authors {
		if n := personName(p); n != "" {
			return n
		}
	}
	return ""
}

func personName(p *gofeed.Person) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(p.Name)
}

// normalizeTags：原样、条目内去重、不归一（E-10-09 / UC-10-06：
// 「Go语言」「Go」「 Go语言 」→ 两项）。
func normalizeTags(tags []string) []string {
	out := make([]string, 0, len(tags))
	seen := make(map[string]struct{}, len(tags))
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func derefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}
