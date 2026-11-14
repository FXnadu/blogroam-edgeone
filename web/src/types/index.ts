export interface Article {
  id: string;
  title: string;
  blog_id: string;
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
  name: string;
  site_url: string;
  icon_url: string | null;
  status: 'normal' | 'abnormal' | 'offline';
  last_success_at: string | null;
  description: string | null;
}

export interface BlogListItem extends Blog {
  claimed: boolean;
  tags: string[];
}

export interface BlogsResponse {
  items: BlogListItem[];
  next_cursor: string | null;
  total: number;
}

export interface BlogDetailResponse {
  blog: Blog;
  claimed: boolean;
  tags: string[];
}
