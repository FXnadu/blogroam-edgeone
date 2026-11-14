// Shared utilities and mock API client for static preview

const MOCK_DELAY = 300;

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function mockFileFromPath(path) {
  const pathname = path.split('?')[0];
  const segments = pathname.replace(/^\/api\/v1\/?/, '').split('/').filter(Boolean);

  if (segments[0] === 'blogs' && segments.length === 2) {
    return 'blog';
  }
  if (segments[0] === 'blogs' && segments.length === 3 && segments[2] === 'articles') {
    return 'blog-articles';
  }
  return segments[0] ?? 'unknown';
}

async function mockFetch(path) {
  const file = mockFileFromPath(path);
  const res = await fetch(`/mock/${file}.json`);
  if (!res.ok) throw new Error(`mock fetch failed: ${res.status}`);
  await sleep(MOCK_DELAY);
  return res.json();
}

async function fetchFeed(cursor = null, limit = 30) {
  const params = new URLSearchParams();
  if (cursor) params.set('cursor', cursor);
  params.set('limit', String(limit));
  return mockFetch(`/api/v1/feed?${params.toString()}`);
}

async function searchArticles(q = '', tag = '', cursor = null, limit = 30) {
  const params = new URLSearchParams();
  if (q) params.set('q', q);
  if (tag) params.set('tag', tag);
  if (cursor) params.set('cursor', cursor);
  params.set('limit', String(limit));
  return mockFetch(`/api/v1/search?${params.toString()}`);
}

async function fetchBlogs(cursor = null, tag = '', limit = 30) {
  const params = new URLSearchParams();
  if (cursor) params.set('cursor', cursor);
  if (tag) params.set('tag', tag);
  params.set('limit', String(limit));
  return mockFetch(`/api/v1/blogs?${params.toString()}`);
}

async function fetchBlog(id) {
  return mockFetch(`/api/v1/blogs/${id}`);
}

async function fetchBlogArticles(id, cursor = null, limit = 30) {
  const params = new URLSearchParams();
  if (cursor) params.set('cursor', cursor);
  params.set('limit', String(limit));
  return mockFetch(`/api/v1/blogs/${id}/articles?${params.toString()}`);
}

function statusText(status) {
  switch (status) {
    case 'normal': return '正常';
    case 'abnormal': return '源暂时不可用';
    case 'offline': return '已下架';
    default: return status;
  }
}

function formatRelativeTime(iso) {
  if (!iso) return '未知时间';
  const date = new Date(iso);
  const now = new Date();
  const diff = now.getTime() - date.getTime();
  const seconds = Math.floor(diff / 1000);
  const minutes = Math.floor(seconds / 60);
  const hours = Math.floor(minutes / 60);
  const days = Math.floor(hours / 24);
  if (seconds < 60) return '刚刚';
  if (minutes < 60) return `${minutes} 分钟前`;
  if (hours < 24) return `${hours} 小时前`;
  if (days < 30) return `${days} 天前`;
  return formatDate(iso);
}

function formatDate(iso) {
  if (!iso) return '未知时间';
  const date = new Date(iso);
  return date.toLocaleDateString('zh-CN', { year: 'numeric', month: 'long', day: 'numeric' });
}

function beijingDateString(date) {
  return (date ?? new Date()).toLocaleDateString('sv', { timeZone: 'Asia/Shanghai' });
}

function formatDayGroup(dayGroup) {
  const today = beijingDateString();
  const yesterday = beijingDateString(new Date(Date.now() - 86400000));
  if (dayGroup === today) return '今天';
  if (dayGroup === yesterday) return '昨天';
  const date = new Date(dayGroup);
  return date.toLocaleDateString('zh-CN', { month: 'long', day: 'numeric' });
}

function escapeHtml(text) {
  const div = document.createElement('div');
  div.textContent = text;
  return div.innerHTML;
}

// Feed page logic
function initFeed() {
  const loadingEl = document.getElementById('feed-loading');
  const emptyEl = document.getElementById('feed-empty');
  const errorEl = document.getElementById('feed-error');
  const listEl = document.getElementById('feed-list');
  const moreEl = document.getElementById('feed-more');
  const loadMoreBtn = document.getElementById('feed-load-more');
  const retryBtn = document.getElementById('feed-retry');

  let nextCursor = null;
  let isLoading = false;

  function renderArticle(article) {
    const tagsHtml = article.tags.map((tag) => `<span class="tag">${escapeHtml(tag)}</span>`).join('');
    return `
      <article class="feed-card">
        <a href="${escapeHtml(article.url)}" target="_blank" rel="noopener noreferrer" class="feed-card-link">
          <h3 class="feed-title">${escapeHtml(article.title)}</h3>
          <div class="feed-meta">
            <span class="feed-source">${escapeHtml(article.blog_name)}</span>
            ${article.author && article.author !== article.blog_name ? `<span>· ${escapeHtml(article.author)}</span>` : ''}
            <span title="${escapeHtml(article.published_at)}">· ${formatDayGroup(article.day_group)}</span>
          </div>
          ${article.summary ? `<p class="feed-summary">${escapeHtml(article.summary)}</p>` : ''}
          ${article.tags.length ? `<div class="feed-tags">${tagsHtml}</div>` : ''}
        </a>
      </article>
    `;
  }

  function renderGroup(dayGroup, articles) {
    const dayLabel = formatDayGroup(dayGroup);
    const html = articles.map(renderArticle).join('');
    return `
      <section class="day-group">
        <h2 class="day-title">${escapeHtml(dayLabel)}</h2>
        <div class="day-articles">${html}</div>
      </section>
    `;
  }

  async function loadFeed() {
    if (isLoading) return;
    isLoading = true;
    loadingEl.style.display = 'block';
    errorEl.style.display = 'none';

    try {
      const data = await fetchFeed(nextCursor || undefined, 30);
      nextCursor = data.next_cursor;

      if (data.items.length === 0 && !listEl.innerHTML.trim()) {
        emptyEl.style.display = 'block';
        loadingEl.style.display = 'none';
        return;
      }

      const grouped = new Map();
      for (const item of data.items) {
        if (!grouped.has(item.day_group)) grouped.set(item.day_group, []);
        grouped.get(item.day_group).push(item);
      }

      for (const dayGroup of data.day_groups) {
        const articles = grouped.get(dayGroup);
        if (!articles) continue;
        const existing = listEl.querySelector(`[data-day="${dayGroup}"]`);
        if (existing) {
          const container = existing.querySelector('.day-articles');
          container.insertAdjacentHTML('beforeend', articles.map(renderArticle).join(''));
        } else {
          const section = document.createElement('section');
          section.className = 'day-group';
          section.setAttribute('data-day', dayGroup);
          section.innerHTML = renderGroup(dayGroup, articles);
          listEl.appendChild(section);
        }
      }

      loadingEl.style.display = 'none';
      moreEl.style.display = nextCursor ? 'block' : 'none';
    } catch (err) {
      console.error(err);
      loadingEl.style.display = 'none';
      errorEl.style.display = 'block';
    } finally {
      isLoading = false;
    }
  }

  loadMoreBtn.addEventListener('click', loadFeed);
  retryBtn.addEventListener('click', loadFeed);
  loadFeed();
}

// Search page logic
function initSearch() {
  const form = document.getElementById('search-form');
  const input = document.getElementById('search-input');
  const tagEl = document.getElementById('search-tag');
  const tagNameEl = document.getElementById('search-tag-name');
  const clearTagBtn = document.getElementById('search-clear-tag');
  const loadingEl = document.getElementById('search-loading');
  const emptyEl = document.getElementById('search-empty');
  const errorEl = document.getElementById('search-error');
  const resultsEl = document.getElementById('search-results');
  const moreEl = document.getElementById('search-more');
  const loadMoreBtn = document.getElementById('search-load-more');
  const retryBtn = document.getElementById('search-retry');

  let currentQ = '';
  let currentTag = '';
  let nextCursor = null;
  let isLoading = false;

  function renderArticle(article) {
    const tagsHtml = article.tags.map((tag) => `<span class="tag">${escapeHtml(tag)}</span>`).join('');
    return `
      <article class="result-card">
        <a href="${escapeHtml(article.url)}" target="_blank" rel="noopener noreferrer" class="result-link">
          <h3 class="result-title">${escapeHtml(article.title)}</h3>
          <div class="result-meta">
            <span class="result-source">${escapeHtml(article.blog_name)}</span>
            ${article.author && article.author !== article.blog_name ? `<span>· ${escapeHtml(article.author)}</span>` : ''}
            <span title="${escapeHtml(article.published_at)}">· ${formatRelativeTime(article.published_at)}</span>
          </div>
          ${article.summary ? `<p class="result-summary">${escapeHtml(article.summary)}</p>` : ''}
          ${article.tags.length ? `<div class="result-tags">${tagsHtml}</div>` : ''}
        </a>
      </article>
    `;
  }

  async function doSearch(append = false) {
    if (isLoading) return;
    isLoading = true;
    loadingEl.style.display = 'block';
    errorEl.style.display = 'none';
    if (!append) {
      resultsEl.innerHTML = '';
      nextCursor = null;
    }

    try {
      const data = await searchArticles(currentQ, currentTag, nextCursor || undefined, 30);
      nextCursor = data.next_cursor;

      if (data.items.length === 0 && !append) {
        emptyEl.style.display = 'block';
        loadingEl.style.display = 'none';
        return;
      }

      emptyEl.style.display = 'none';
      resultsEl.insertAdjacentHTML('beforeend', data.items.map(renderArticle).join(''));
      moreEl.style.display = nextCursor ? 'block' : 'none';
      loadingEl.style.display = 'none';
    } catch (err) {
      console.error(err);
      loadingEl.style.display = 'none';
      errorEl.style.display = 'block';
    } finally {
      isLoading = false;
    }
  }

  form.addEventListener('submit', (e) => {
    e.preventDefault();
    currentQ = input.value.trim();
    doSearch(false);
  });

  clearTagBtn.addEventListener('click', () => {
    currentTag = '';
    tagEl.style.display = 'none';
    doSearch(false);
  });

  loadMoreBtn.addEventListener('click', () => doSearch(true));
  retryBtn.addEventListener('click', () => doSearch(false));

  const params = new URLSearchParams(window.location.search);
  const tagParam = params.get('tag');
  if (tagParam) {
    currentTag = tagParam;
    tagNameEl.textContent = currentTag;
    tagEl.style.display = 'block';
  }
  const qParam = params.get('q');
  if (qParam) {
    currentQ = qParam;
    input.value = currentQ;
  }
  doSearch(false);
}

// Blogs directory logic
function initBlogs() {
  const loadingEl = document.getElementById('blogs-loading');
  const emptyEl = document.getElementById('blogs-empty');
  const errorEl = document.getElementById('blogs-error');
  const listEl = document.getElementById('blogs-list');
  const moreEl = document.getElementById('blogs-more');
  const loadMoreBtn = document.getElementById('blogs-load-more');
  const retryBtn = document.getElementById('blogs-retry');

  let nextCursor = null;
  let isLoading = false;

  function renderBlog(blog) {
    return `
      <article class="blog-card">
        <a href="/blogs/detail.html?id=${encodeURIComponent(blog.id)}" class="blog-card-link">
          <div class="blog-header">
            <h3 class="blog-name">${escapeHtml(blog.name)}</h3>
            ${blog.claimed ? '<span class="blog-claimed">已认领</span>' : ''}
            <span class="blog-status ${blog.status}">${statusText(blog.status)}</span>
          </div>
          <p class="blog-desc">${blog.description ? escapeHtml(blog.description) : '暂无简介'}</p>
          <div class="blog-meta">
            <span>最近更新：${blog.last_success_at ? formatRelativeTime(blog.last_success_at) : '无'}</span>
          </div>
          ${blog.tags.length ? `<div class="blog-tags">${blog.tags.map((tag) => `<span class="tag">${escapeHtml(tag)}</span>`).join('')}</div>` : ''}
        </a>
      </article>
    `;
  }

  async function loadBlogs() {
    if (isLoading) return;
    isLoading = true;
    loadingEl.style.display = 'block';
    errorEl.style.display = 'none';

    try {
      const data = await fetchBlogs(nextCursor || undefined, '', 30);
      nextCursor = data.next_cursor;

      if (data.items.length === 0 && !listEl.innerHTML.trim()) {
        emptyEl.style.display = 'block';
        loadingEl.style.display = 'none';
        return;
      }

      listEl.insertAdjacentHTML('beforeend', data.items.map(renderBlog).join(''));
      moreEl.style.display = nextCursor ? 'block' : 'none';
      loadingEl.style.display = 'none';
    } catch (err) {
      console.error(err);
      loadingEl.style.display = 'none';
      errorEl.style.display = 'block';
    } finally {
      isLoading = false;
    }
  }

  loadMoreBtn.addEventListener('click', loadBlogs);
  retryBtn.addEventListener('click', loadBlogs);
  loadBlogs();
}

// Blog detail logic
function initBlogDetail() {
  const params = new URLSearchParams(window.location.search);
  const id = params.get('id');

  const loadingEl = document.getElementById('blog-detail-loading');
  const errorEl = document.getElementById('blog-detail-error');
  const contentEl = document.getElementById('blog-detail-content');
  const articlesSection = document.getElementById('blog-articles-section');
  const articlesListEl = document.getElementById('blog-articles-list');
  const articlesMoreEl = document.getElementById('blog-articles-more');
  const articlesLoadMoreBtn = document.getElementById('blog-articles-load-more');
  const retryBtn = document.getElementById('blog-detail-retry');

  let nextCursor = null;
  let isLoading = false;
  let blogStatus = 'normal';

  function renderBlogDetail(blog, claimed, tags) {
    return `
      <div class="blog-detail-card">
        <div class="blog-detail-header">
          <h1 class="blog-detail-name">${escapeHtml(blog.name)}</h1>
          ${claimed ? '<span class="blog-detail-claimed">已认领</span>' : ''}
          <span class="blog-detail-status ${blog.status}">${statusText(blog.status)}</span>
        </div>
        <p class="blog-detail-desc">${blog.description ? escapeHtml(blog.description) : '暂无简介'}</p>
        <div class="blog-detail-meta">
          <a href="${escapeHtml(blog.site_url)}" target="_blank" rel="noopener noreferrer">访问站点</a>
          <span>· 最近更新：${blog.last_success_at ? formatRelativeTime(blog.last_success_at) : '无'}</span>
        </div>
        ${tags.length ? `<div class="blog-detail-tags">${tags.map((tag) => `<span class="tag">${escapeHtml(tag)}</span>`).join('')}</div>` : ''}
      </div>
    `;
  }

  function renderArticle(article) {
    return `
      <article class="article-card">
        <a href="${escapeHtml(article.url)}" target="_blank" rel="noopener noreferrer" class="article-link">
          <h3 class="article-title">${escapeHtml(article.title)}</h3>
          <div class="article-meta">
            ${article.author ? `<span>${escapeHtml(article.author)} · </span>` : ''}
            <span>${formatRelativeTime(article.published_at)}</span>
          </div>
          ${article.summary ? `<p class="article-summary">${escapeHtml(article.summary)}</p>` : ''}
        </a>
      </article>
    `;
  }

  async function loadDetail() {
    loadingEl.style.display = 'block';
    errorEl.style.display = 'none';
    try {
      const data = await fetchBlog(id);
      blogStatus = data.blog.status;
      contentEl.innerHTML = renderBlogDetail(data.blog, data.claimed, data.tags);
      loadingEl.style.display = 'none';

      if (blogStatus === 'offline') {
        articlesSection.style.display = 'none';
        return;
      }

      articlesSection.style.display = 'block';
      loadArticles();
    } catch (err) {
      console.error(err);
      loadingEl.style.display = 'none';
      errorEl.style.display = 'block';
    }
  }

  async function loadArticles() {
    if (isLoading) return;
    isLoading = true;

    try {
      const data = await fetchBlogArticles(id, nextCursor || undefined, 30);
      nextCursor = data.next_cursor;

      if (data.items.length === 0 && !articlesListEl.innerHTML.trim()) {
        articlesListEl.innerHTML = '<p class="empty">这个博客还没有抓取到文章。</p>';
      } else {
        articlesListEl.insertAdjacentHTML('beforeend', data.items.map(renderArticle).join(''));
      }

      articlesMoreEl.style.display = nextCursor ? 'block' : 'none';
    } catch (err) {
      console.error(err);
    } finally {
      isLoading = false;
    }
  }

  retryBtn.addEventListener('click', loadDetail);
  articlesLoadMoreBtn.addEventListener('click', loadArticles);

  if (!id) {
    loadingEl.style.display = 'none';
    errorEl.style.display = 'block';
    errorEl.textContent = '博客 ID 缺失';
    return;
  }

  loadDetail();
}

// Initialize based on current page
document.addEventListener('DOMContentLoaded', () => {
  if (document.getElementById('feed-app')) initFeed();
  if (document.getElementById('search-app')) initSearch();
  if (document.getElementById('blogs-app')) initBlogs();
  if (document.getElementById('blog-detail-app')) initBlogDetail();
});
