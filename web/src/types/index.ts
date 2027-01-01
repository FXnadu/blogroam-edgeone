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
  /** 收录来源：个人站形态下只有 curated（站长手工添加），字段保留以免改动面扩散。 */
  origin: 'curated';
  blog_tags: string[];
}

export interface BlogListItem extends Blog {
  tags: string[];
}

export interface BlogsResponse {
  items: BlogListItem[];
  /** 目录按页码翻页，不再产出游标；恒为 null，只保留通用包络字段。 */
  next_cursor: string | null;
  /** 本次实际返回的页码。 */
  page: number;
  /** 全目录收录总数，供页首「已收录 N 个博客」；不随 q 变。 */
  total: number;
  /** 当前筛选条件下的条数，分页器用它算总页数；无筛选时等于 total。 */
  matched: number;
}

export interface BlogDetailResponse {
  blog: Blog;
  tags: string[];
}
