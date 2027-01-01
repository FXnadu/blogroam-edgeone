-- 0001_init.sql · 个人站 v1 基线（PostgreSQL / EdgeOne Makers）
--
-- 口径：
--   - 无账号、无会话、无认领、无投稿、无发信。只有「源 / 文章 / 标签 / 抓取轮次」。
--   - 时间列一律 bigint unix 秒（UTC），与 core/model 现有扫描类型保持一致，避免全量改代码。
--   - 全部幂等：可重复执行。执行的 DDL 用 `makers db sql <db> -f db/migrations/0001_init.sql`。
--
-- 与 SQLite 基线的差异：
--   - users / sessions / magic_links / oauth_states / claims / submissions /
--     notification_outbox / notifications / settings 全部不存在。
--   - 部分唯一索引与 ON CONFLICT 语义一致，去重规则不变（guid 优先，normalized_url 回退）。

create table if not exists sources (
    id                   text primary key,
    name                 text        not null,
    site_url             text        not null,
    feed_url             text        not null unique,
    status               text        not null default 'normal'
                         check (status in ('normal', 'abnormal', 'offline')),
    description          text,
    consecutive_failures integer     not null default 0,
    last_success_at      bigint,
    last_checked_at      bigint,
    last_failure_reason  text,
    created_at           bigint      not null
);

create index if not exists idx_sources_status on sources (status);

create table if not exists articles (
    id             text primary key,
    source_id      text   not null references sources (id) on delete cascade,
    guid           text,
    url            text   not null,
    normalized_url text   not null,
    title          text   not null,
    author         text,
    published_at   bigint not null,
    summary        text,
    first_seen_at  bigint not null
);

-- C-06：guid 优先（非空时唯一），normalized_url 回退唯一
create unique index if not exists idx_articles_guid
    on articles (guid) where guid is not null;
create unique index if not exists idx_articles_normalized_url
    on articles (normalized_url);

-- 前台时间流复合游标 + 源内列表
create index if not exists idx_articles_feed_cursor
    on articles (published_at desc, id desc);
create index if not exists idx_articles_source_time
    on articles (source_id, published_at desc);

create table if not exists tags (
    tag text primary key
);

create table if not exists article_tags (
    article_id text not null references articles (id) on delete cascade,
    tag        text not null references tags (tag) on delete cascade,
    unique (article_id, tag)
);

create index if not exists idx_article_tags_tag on article_tags (tag, article_id);

create table if not exists crawl_runs (
    id              text primary key,
    started_at      bigint not null,
    finished_at     bigint,
    status          text   not null
                    check (status in ('running', 'completed', 'deadline_exceeded', 'failed')),
    cursor          text,
    sources_due     integer not null default 0,
    sources_ok      integer not null default 0,
    sources_failed  integer not null default 0,
    error_summary   text
);

create index if not exists idx_crawl_runs_status_started on crawl_runs (status, started_at desc);

-- 防重入：全局最多一条 running（并发 tick 直接复用或拒绝）
create unique index if not exists idx_crawl_runs_single_running
    on crawl_runs ((true)) where status = 'running';
