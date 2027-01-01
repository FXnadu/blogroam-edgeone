export interface Article {
  id: string;
  title: string;
  blog_id: string;
  blog_no: number | null;
  blog_name: string;
  blog_icon_url: string | null;
  author: string | null;
  published_at: string;
  url: string;
  tags: string[];
  summary: string | null;
  day_group: string;
}

export interface FeedResponse {
  items: Article[];
  next_cursor: string | null;
  day_groups: string[];
}

export interface SearchResponse {
  items: Article[];
  next_cursor: string | null;
  total_capped: boolean;
}

export interface Blog {
  id: string;
  no: number | null;
  name: string;
  site_url: string;
  icon_url: string | null;
  status: 'normal' | 'abnormal' | 'offline';
  last_success_at: string | null;
  description: string | null;
  /** 收录来源（迁移 0012）：curated = 系统订阅、submitted = 用户申请审核通过；只读。 */
  origin: 'curated' | 'submitted';
  /** 博客自填标签；与下面 BlogListItem.tags（文章派生）不同源。 */
  blog_tags: string[];
}

export interface BlogListItem extends Blog {
  claimed: boolean;
  tags: string[];
}

export interface BlogsResponse {
  items: BlogListItem[];
  /** 目录按页码翻页（F-03 §6），不再产出游标；恒为 null，只保留通用包络字段。 */
  next_cursor: string | null;
  /** 本次实际返回的页码：越界页由服务端收敛到最后一页后回显。 */
  page: number;
  /** 全目录收录总数，供页首「已收录 N 个博客」；不随 tag / blog_tag / q 变。 */
  total: number;
  /** 当前筛选条件下的条数，分页器用它算总页数；无筛选时等于 total。 */
  matched: number;
}

export interface BlogDetailResponse {
  blog: Blog;
  claimed: boolean;
  tags: string[];
}
