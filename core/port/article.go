// Package port 定义核心与适配器之间的共享契约（接口 + 接口参数类型）。
// 接口按消费者需要拆小，不做万能 Repository；实现在 adapter/outbound。
// 本包只允许依赖标准库与 core 内部（结构 §2 铁律）。
package port

import (
	"context"
	"encoding/base64"
	"strconv"
	"strings"

	"blogroam/core/model"
)

// FeedQuery 是信息流查询参数（F-01 §6：?cursor=&limit=&tag=）。
// 随 ArticleReader 定义在 port，避免 port 反向 import 用例包（结构 §4.1）。
type FeedQuery struct {
	Cursor string // 不透明；空 = 第一页
	Limit  int    // 0 = 用默认值（X-01 §3；由实现收敛到上限）
	Tag    string // 空 = 不筛选；原样精确匹配（F-2.5）
}

// SearchQuery 是搜索查询参数（F-02 §6：?q=&tag=&cursor=&limit=）。
type SearchQuery struct {
	Q      string // 已 trim；空 = 不筛选标题
	Tag    string // 空 = 不筛选；原样精确匹配
	Cursor string
	Limit  int
}

// ArticleReader 是信息流 / 搜索的读取端口（feed / search 用例依赖）。
type ArticleReader interface {
	Feed(ctx context.Context, q FeedQuery) ([]*model.Article, error)
	Search(ctx context.Context, q SearchQuery) ([]*model.Article, error)
}

// ArticleWriter 是抓取幂等入库端口（ingest 用例依赖；F-10 / 需求 4.4）。
// 唯一约束见 X-02 C-06：GUID 优先 + 规范化 URL 回退；冲突一律忽略（不更新旧值）。
// 返回**新插入**的文章 ID（条目 ID 由适配层生成，结构 §4.1「id 生成形式由适配层决定」），
// 供用例只为新文章发布 ArticleDiscovered 事件。
type ArticleWriter interface {
	UpsertBatch(ctx context.Context, items []*model.Article) ([]model.ArticleID, error)
}

// cursorSep 是复合 cursor 内部的分隔符；对外编码后不透明。
const cursorSep = "|"

// EncodeCursor 把复合键 (published_at, id) 编码为不透明 cursor（X-01 §1：
// 客户端不解析）。写入侧（httpapi，T-3.1）与读取侧（repository）共用本函数，
// 保证两侧格式永远一致——这正是它放在 port 的原因。
func EncodeCursor(publishedAt int64, id string) string {
	raw := strconv.FormatInt(publishedAt, 10) + cursorSep + id
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// DecodeCursor 解码不透明 cursor；格式非法时 ok=false（按 E-01-02 回落第一页）。
func DecodeCursor(s string) (publishedAt int64, id string, ok bool) {
	if s == "" {
		return 0, "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return 0, "", false
	}
	parts := strings.SplitN(string(raw), cursorSep, 2)
	if len(parts) != 2 {
		return 0, "", false
	}
	at, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || parts[1] == "" {
		return 0, "", false
	}
	return at, parts[1], true
}
