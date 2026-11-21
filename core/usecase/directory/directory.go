// Package directory 承载博客目录与详情查询（F-03 / T-3.4）。
//
// 本包是 B 新增的能力包（结构 §3「能力可插拔」：新增包 + 组合根注册，
// 不改任何已有 core 包）。专属契约（BlogCard / ListQuery / Store）按
// 结构 §4.1 就近定义：claimed 与目录 tags[] 都是派生值，不落库、
// 不进 core/model，避免出现第二份事实来源（F-03 §9）。
package directory

import (
	"context"
	"errors"

	"blogroam/core/model"
)

// ErrNotFound 表示博客不存在（E-03-01 → 404）。
var ErrNotFound = errors.New("directory: 博客不存在")

// ListQuery 是目录 / 博客文章列表的分页参数（limit 收敛由 inbound 完成；
// tag 为**文章派生 tag** 精确过滤，与 /search 的文章级 tag 语义不同，见 F-03 §6；
// BlogTag 为**博客自填标签**整项过滤，两者是不同数据源，可同时使用）。
//
// 两条列表用两套分页：目录按 Page 页码翻（页码要能直接跳、能分享，X-01 §1.2），
// 博客文章按 Cursor 游标翻（X-01 §1：cursor 不透明、客户端不解析）。
// 各自的读取实现只认自己那一个字段，另一个留零值即可。
type ListQuery struct {
	// Page 是目录页码，从 1 开始；小于 1 按第一页处理。
	Page    int
	Cursor  string
	Limit   int
	Tag     string
	BlogTag string
	// Q 是成员搜索关键词（博客名 / 站点域名 / 简介子串匹配），与 /search
	// 的文章搜索相互独立：不参与时间窗口裁剪，也不做关键词长度拒绝。
	Q string
}

// Filtered 报告本次查询是否带筛选条件（tag / blog_tag / q 任一非空）。
// 目录的「筛选后条数」与「收录总数」在 SQL 上是两条 COUNT，inbound 用它
// 决定要不要多跑一条——无筛选时两者必然相等。
func (q ListQuery) Filtered() bool {
	return q.Tag != "" || q.BlogTag != "" || q.Q != ""
}

// BlogCard 是目录条目投影（F-03 §4：claimed / tags 为派生值）。
type BlogCard struct {
	Blog    model.Blog
	Claimed bool
	Tags    []model.Tag
}

// Store 是本用例的持久化契约（adapter/outbound/sqlite 结构性实现；
// §4.1：查询类型随用例，避免 port 反向依赖）。
type Store interface {
	// ListBlogs 按 q.Page 返回目录一页（含派生 claimed 与 tags；offline 保留记录，
	// E-03-02「已下架」由前端按 status 映射）。
	ListBlogs(ctx context.Context, q ListQuery) ([]*BlogCard, error)
	// CountBlogs 返回目录收录的博客总数（含 offline 保留记录；不受
	// tag / page 影响，供目录页展示「已收录 N 个博客」）。
	CountBlogs(ctx context.Context) (int, error)
	// CountBlogsFiltered 返回与 ListBlogs 同一套筛选条件命中的条数
	// （忽略 Page），供分页器算总页数；无筛选时与 CountBlogs 相等。
	CountBlogsFiltered(ctx context.Context, q ListQuery) (int, error)
	// GetBlog 返回单个博客详情；不存在返回 ErrNotFound。
	GetBlog(ctx context.Context, id model.BlogID) (*BlogCard, error)
	// GetBlogByNo 按公开编号（类 QQ 号）返回博客详情；不存在返回 ErrNotFound。
	GetBlogByNo(ctx context.Context, no int64) (*BlogCard, error)
	// BlogArticles 返回该博客的文章列表（时间倒序 + 复合 cursor；
	// offline 博客不展示文章，返回空，E-03-02）。
	BlogArticles(ctx context.Context, id model.BlogID, q ListQuery) ([]*model.Article, error)
	// NamesOf 批量取博客名（卡片投影 blog_name 用，避免 N+1）。
	NamesOf(ctx context.Context, ids []model.BlogID) (map[model.BlogID]string, error)
	// IconsOf 批量取站点图标（卡片投影 blog_icon_url 用，避免 N+1）。
	IconsOf(ctx context.Context, ids []model.BlogID) (map[model.BlogID]string, error)
	// NosOf 批量取公开编号（卡片投影 blog_no 用，避免 N+1）。
	NosOf(ctx context.Context, ids []model.BlogID) (map[model.BlogID]int64, error)
}

// UseCase 是目录查询用例（组合根装配：directory.New(store)）。
type UseCase struct {
	store Store
}

// New 构造用例。
func New(store Store) *UseCase {
	return &UseCase{store: store}
}

// List 返回目录一页。
func (uc *UseCase) List(ctx context.Context, q ListQuery) ([]*BlogCard, error) {
	return uc.store.ListBlogs(ctx, q)
}

// Total 返回目录收录的博客总数。
func (uc *UseCase) Total(ctx context.Context) (int, error) {
	return uc.store.CountBlogs(ctx)
}

// Matched 返回与 List 同一套筛选条件的条数（分页器算总页数用）。
func (uc *UseCase) Matched(ctx context.Context, q ListQuery) (int, error) {
	return uc.store.CountBlogsFiltered(ctx, q)
}

// Get 返回博客详情。
func (uc *UseCase) Get(ctx context.Context, id model.BlogID) (*BlogCard, error) {
	return uc.store.GetBlog(ctx, id)
}

// GetByNo 按公开编号返回博客详情。
func (uc *UseCase) GetByNo(ctx context.Context, no int64) (*BlogCard, error) {
	return uc.store.GetBlogByNo(ctx, no)
}

// Articles 返回该博客的文章列表。
func (uc *UseCase) Articles(ctx context.Context, id model.BlogID, q ListQuery) ([]*model.Article, error) {
	return uc.store.BlogArticles(ctx, id, q)
}

// NamesOf 批量取博客名（卡片 blog_name 投影）。
func (uc *UseCase) NamesOf(ctx context.Context, ids []model.BlogID) (map[model.BlogID]string, error) {
	return uc.store.NamesOf(ctx, ids)
}

// IconsOf 批量取站点图标（卡片 blog_icon_url 投影）。
func (uc *UseCase) IconsOf(ctx context.Context, ids []model.BlogID) (map[model.BlogID]string, error) {
	return uc.store.IconsOf(ctx, ids)
}

// NosOf 批量取公开编号（卡片 blog_no 投影）。
func (uc *UseCase) NosOf(ctx context.Context, ids []model.BlogID) (map[model.BlogID]int64, error) {
	return uc.store.NosOf(ctx, ids)
}
