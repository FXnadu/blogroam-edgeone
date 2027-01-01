// Package handler：前台只读接口。
//
// 路由：GET /api/v1/read?op=<feed|search|blogs|blog|blog-articles>
//
// 为什么所有端点塞在一个文件、一个路由里：
//  1. 构建器会把 cloud-functions 下的 .go 拍平成一个 main.go，每个文件只取一个入口
//     Handler，其余函数按「文件名_原名」改名搬到末尾；不含入口函数的文件会被整份丢弃，
//     所以跨文件共用 helper 做不到。
//  2. 通配路由只能写成 [[path]] 目录，而构建器在 Windows 上把路径分隔符以反斜杠写进
//     路由正则（\v 触发 unknown escape），本地无法编译验证，只能靠平台构建。
//  于是这里用单一入口按 op 分派：逻辑单点、本地可 go build、不依赖平台的路径魔法。
//
// 安全：artifact secret key 只在服务端使用；浏览器侧任何请求都拿不到表权限（pk 访问会 42501）。
package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	readDefaultLimit = 30
	readMaxLimit     = 100
	readMaxQueryRune = 64
)

type readPG struct {
	base string
	sk   string
}

// Handler 只读接口总入口。
func Handler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		readFail(w, http.StatusMethodNotAllowed, "method_not_allowed", "只支持 GET")
		return
	}

	conf, err := readLoadPG()
	if err != nil {
		readFail(w, http.StatusInternalServerError, "db_unavailable", err.Error())
		return
	}

	q := r.URL.Query()
	switch strings.TrimSpace(q.Get("op")) {
	case "feed":
		readFeed(w, conf, q)
	case "search":
		readSearch(w, conf, q)
	case "blogs":
		readBlogList(w, conf, q)
	case "blog":
		readBlogDetail(w, conf, q)
	case "blog-articles":
		readBlogArticles(w, conf, q)
	case "status":
		readStatus(w, conf)
	default:
		readFail(w, http.StatusBadRequest, "bad_op", "缺少或无法识别的 op，可用：feed、search、blogs、blog、blog-articles")
	}
}

// ---------------------------------------------------------------- 各端点

func readFeed(w http.ResponseWriter, conf readPG, q url.Values) {
	limit := readLimit(q)
	where := []string{}
	if cursor := strings.TrimSpace(q.Get("cursor")); cursor != "" {
		clause, err := readCursorClause(cursor)
		if err != nil {
			readFail(w, http.StatusBadRequest, "bad_cursor", err.Error())
			return
		}
		where = append(where, clause)
	}

	items, next, err := readArticles(conf, where, limit)
	if err != nil {
		readFail(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}

	groups := make([]string, 0, 8)
	seen := map[string]struct{}{}
	for _, it := range items {
		g, _ := it["day_group"].(string)
		if g == "" {
			continue
		}
		if _, ok := seen[g]; ok {
			continue
		}
		seen[g] = struct{}{}
		groups = append(groups, g)
	}

	readOK(w, map[string]any{
		"items":       items,
		"next_cursor": next,
		"day_groups":  groups,
	})
}

func readSearch(w http.ResponseWriter, conf readPG, q url.Values) {
	limit := readLimit(q)
	where := []string{}

	if term := readCleanTerm(q.Get("q")); term != "" {
		// 值交给 url.Values 统一编码一次；不要预先 QueryEscape，否则 % 会被二次编码成 %25。
		where = append(where, "title=ilike.*"+term+"*")
	}
	if tag := strings.TrimSpace(q.Get("tag")); tag != "" {
		where = append(where, "article_tags.tag=eq."+tag)
	}
	if cursor := strings.TrimSpace(q.Get("cursor")); cursor != "" {
		clause, err := readCursorClause(cursor)
		if err != nil {
			readFail(w, http.StatusBadRequest, "bad_cursor", err.Error())
			return
		}
		where = append(where, clause)
	}

	items, next, err := readArticles(conf, where, limit)
	if err != nil {
		readFail(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	readOK(w, map[string]any{
		"items":        items,
		"next_cursor":  next,
		"total_capped": false,
	})
}

func readBlogList(w http.ResponseWriter, conf readPG, q url.Values) {
	limit := readLimit(q)
	page := 1
	if raw := strings.TrimSpace(q.Get("page")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			page = n
		}
	}

	term := readCleanTerm(q.Get("q"))
	base := url.Values{}
	base.Set("select", "id,name,site_url,status,description,last_success_at,created_at")
	base.Set("order", "created_at.asc,id.asc")
	if term != "" {
		like := "*" + term + "*"
		base.Set("or", fmt.Sprintf("(name.ilike.%s,site_url.ilike.%s,description.ilike.%s)", like, like, like))
	}

	pageQuery := base.Encode() + "&limit=" + strconv.Itoa(limit) + "&offset=" + strconv.Itoa((page-1)*limit)
	rows, _, err := readSelectRaw(conf, "sources", pageQuery)
	if err != nil {
		readFail(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}

	// Data API 不回 Content-Range 计数头（实测恒为空），所以总数直接用「只取 id」的
	// 轻查询自己数一遍：源是站长手工维护的，量级在几十到几百，代价可以忽略。
	filterParams := url.Values{}
	filterParams.Set("select", "id")
	if term != "" {
		like := "*" + term + "*"
		filterParams.Set("or", fmt.Sprintf("(name.ilike.%s,site_url.ilike.%s,description.ilike.%s)", like, like, like))
	}
	matched := readCountRows(conf, "sources", filterParams)
	total := matched
	if term != "" {
		allParams := url.Values{}
		allParams.Set("select", "id")
		total = readCountRows(conf, "sources", allParams)
	}

	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		var v struct {
			ID            string  `json:"id"`
			Name          string  `json:"name"`
			SiteURL       string  `json:"site_url"`
			Status        string  `json:"status"`
			Description   *string `json:"description"`
			LastSuccessAt *int64  `json:"last_success_at"`
			CreatedAt     int64   `json:"created_at"`
		}
		if err := json.Unmarshal(row, &v); err != nil {
			continue
		}
		var desc any
		if v.Description != nil {
			desc = *v.Description
		}
		items = append(items, map[string]any{
			"id":             v.ID,
			"no":             nil,
			"name":           v.Name,
			"site_url":       v.SiteURL,
			"icon_url":       nil,
			"status":         v.Status,
			"last_success_at": readISO(v.LastSuccessAt),
			"description":    desc,
			"origin":         "curated",
			"blog_tags":      []string{},
			"tags":           []string{},
		})
	}

	readOK(w, map[string]any{
		"items":       items,
		"next_cursor": nil,
		"page":        page,
		"total":       total,
		"matched":     matched,
	})
}

func readBlogDetail(w http.ResponseWriter, conf readPG, q url.Values) {
	id := strings.TrimSpace(q.Get("id"))
	if id == "" {
		readFail(w, http.StatusBadRequest, "missing_id", "缺少 id")
		return
	}

	params := url.Values{}
	params.Set("select", "id,name,site_url,status,description,last_success_at,created_at")
	params.Set("id", "eq."+id)
	params.Set("limit", "1")

	rows, _, err := readSelectRaw(conf, "sources", params.Encode())
	if err != nil {
		readFail(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	if len(rows) == 0 {
		readFail(w, http.StatusNotFound, "blog_not_found", "这个博客不存在或已下架")
		return
	}

	var v struct {
		ID            string  `json:"id"`
		Name          string  `json:"name"`
		SiteURL       string  `json:"site_url"`
		Status        string  `json:"status"`
		Description   *string `json:"description"`
		LastSuccessAt *int64  `json:"last_success_at"`
		CreatedAt     int64   `json:"created_at"`
	}
	_ = json.Unmarshal(rows[0], &v)

	var desc any
	if v.Description != nil {
		desc = *v.Description
	}

	readOK(w, map[string]any{
		"blog": map[string]any{
			"id":             v.ID,
			"no":             nil,
			"name":           v.Name,
			"site_url":       v.SiteURL,
			"icon_url":       nil,
			"status":         v.Status,
			"last_success_at": readISO(v.LastSuccessAt),
			"description":    desc,
			"origin":         "curated",
			"blog_tags":      []string{},
		},
		"tags": readBlogTags(conf, v.ID),
	})
}

func readBlogArticles(w http.ResponseWriter, conf readPG, q url.Values) {
	id := strings.TrimSpace(q.Get("id"))
	if id == "" {
		readFail(w, http.StatusBadRequest, "missing_id", "缺少 id")
		return
	}

	limit := readLimit(q)
	where := []string{"source_id=eq." + id}
	if cursor := strings.TrimSpace(q.Get("cursor")); cursor != "" {
		clause, err := readCursorClause(cursor)
		if err != nil {
			readFail(w, http.StatusBadRequest, "bad_cursor", err.Error())
			return
		}
		where = append(where, clause)
	}

	items, next, err := readArticles(conf, where, limit)
	if err != nil {
		readFail(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	readOK(w, map[string]any{
		"items":       items,
		"next_cursor": next,
		"day_groups":  []string{},
	})
}

// readStatus 是抓取健康度的只读快照：站长用它确认「定时抓取到底有没有跑」。
// 只暴露计数与最近几轮的时间/结果，不含任何内部凭据或源之外的隐私。
func readStatus(w http.ResponseWriter, conf readPG) {
	counts := map[string]any{}
	for name, table := range map[string]string{"articles": "articles", "sources": "sources"} {
		params := url.Values{}
		params.Set("select", "id")
		counts[name] = readCountRows(conf, table, params)
	}

	runsParams := url.Values{}
	runsParams.Set("select", "id,started_at,finished_at,status,sources_due,sources_ok,sources_failed,error_summary")
	runsParams.Set("order", "started_at.desc")
	runsParams.Set("limit", "10")

	rows, _, err := readSelectRaw(conf, "crawl_runs", runsParams.Encode())
	if err != nil {
		readFail(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}

	runs := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		var v struct {
			ID             string  `json:"id"`
			StartedAt      int64   `json:"started_at"`
			FinishedAt     *int64  `json:"finished_at"`
			Status         string  `json:"status"`
			SourcesDue     int     `json:"sources_due"`
			SourcesOK      int     `json:"sources_ok"`
			SourcesFailed  int     `json:"sources_failed"`
			ErrorSummary   *string `json:"error_summary"`
		}
		if err := json.Unmarshal(row, &v); err != nil {
			continue
		}
		var errSummary any
		if v.ErrorSummary != nil {
			errSummary = *v.ErrorSummary
		}
		runs = append(runs, map[string]any{
			"id":             v.ID,
			"started_at":     time.Unix(v.StartedAt, 0).UTC().Format(time.RFC3339),
			"finished_at":    readISO(v.FinishedAt),
			"status":         v.Status,
			"sources_due":    v.SourcesDue,
			"sources_ok":     v.SourcesOK,
			"sources_failed": v.SourcesFailed,
			"error_summary":  errSummary,
		})
	}

	readOK(w, map[string]any{
		"counts":   counts,
		"last_run": readFirst(runs),
		"runs":     runs,
	})
}

func readFirst(items []map[string]any) any {
	if len(items) == 0 {
		return nil
	}
	return items[0]
}

// ---------------------------------------------------------------- 数据访问

// readArticles 取一页文章（前端 Article 结构），返回 items 与 next_cursor。
func readArticles(conf readPG, where []string, limit int) ([]map[string]any, any, error) {
	selectCols := "id,source_id,url,title,author,published_at,summary,article_tags(tag),sources(name)"
	if readHasTagFilter(where) {
		// 按标签筛选时必须内连接，否则嵌套路数不影响父行。
		selectCols = "id,source_id,url,title,author,published_at,summary,article_tags!inner(tag),sources(name)"
	}

	params := url.Values{}
	params.Set("select", selectCols)
	params.Set("order", "published_at.desc,id.desc")
	params.Set("limit", strconv.Itoa(limit+1)) // 多取一条，用于判断还有没有下一页
	for _, f := range where {
		readAddFilter(params, f)
	}

	rows, _, err := readSelectRaw(conf, "articles", params.Encode())
	if err != nil {
		return nil, nil, err
	}

	items := make([]map[string]any, 0, len(rows))
	var lastCursor any
	for _, row := range rows {
		var v struct {
			ID          string  `json:"id"`
			SourceID    string  `json:"source_id"`
			URL         string  `json:"url"`
			Title       string  `json:"title"`
			Author      *string `json:"author"`
			PublishedAt int64   `json:"published_at"`
			Summary     *string `json:"summary"`
			Tags        []struct {
				Tag string `json:"tag"`
			} `json:"article_tags"`
			Source *struct {
				Name string `json:"name"`
			} `json:"sources"`
		}
		if err := json.Unmarshal(row, &v); err != nil {
			continue
		}

		tags := make([]string, 0, len(v.Tags))
		for _, t := range v.Tags {
			if t.Tag != "" {
				tags = append(tags, t.Tag)
			}
		}
		var author any
		if v.Author != nil {
			author = *v.Author
		}
		var summary any
		if v.Summary != nil {
			summary = *v.Summary
		}
		blogName := ""
		if v.Source != nil {
			blogName = v.Source.Name
		}

		items = append(items, map[string]any{
			"id":            v.ID,
			"title":         v.Title,
			"blog_id":       v.SourceID,
			"blog_no":       nil,
			"blog_name":     blogName,
			"blog_icon_url": nil,
			"author":        author,
			"published_at":  time.Unix(v.PublishedAt, 0).UTC().Format(time.RFC3339),
			"url":           v.URL,
			"tags":          tags,
			"summary":       summary,
			"day_group":     readBeijingDay(v.PublishedAt),
		})
		lastCursor = fmt.Sprintf("%d|%s", v.PublishedAt, v.ID)
	}

	var next any
	if len(rows) > limit {
		items = items[:limit]
		next = lastCursor
	}
	return items, next, nil
}

// readBlogTags 汇总某源已发布文章的标签（内连接嵌入，避免 in.(子查询)）。
func readBlogTags(conf readPG, blogID string) []string {
	params := url.Values{}
	params.Set("select", "tag,articles!inner(source_id)")
	params.Set("articles.source_id", "eq."+blogID)
	params.Set("limit", "500")

	rows, _, err := readSelectRaw(conf, "article_tags", params.Encode())
	if err != nil {
		return []string{}
	}

	out := make([]string, 0, 8)
	seen := map[string]struct{}{}
	for _, row := range rows {
		var v struct {
			Tag string `json:"tag"`
		}
		if json.Unmarshal(row, &v) != nil || v.Tag == "" {
			continue
		}
		if _, ok := seen[v.Tag]; ok {
			continue
		}
		seen[v.Tag] = struct{}{}
		out = append(out, v.Tag)
		if len(out) >= 24 {
			break
		}
	}
	return out
}

// readSelectRaw 执行一次 PostgREST 读，返回原始行与 Content-Range（用于计数）。
func readSelectRaw(conf readPG, table, query string) ([]json.RawMessage, string, error) {
	req, err := http.NewRequest(http.MethodGet, conf.base+"/"+table+"?"+query, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("apikey", conf.sk)
	req.Header.Set("Authorization", "Bearer "+conf.sk)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Prefer", "count=exact")

	resp, err := readHTTP().Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return nil, "", fmt.Errorf("Data API %d: %s", resp.StatusCode, readClip(string(body), 240))
	}

	var rows []json.RawMessage
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, "", err
	}
	return rows, resp.Header.Get("Content-Range"), nil
}

func readLoadPG() (readPG, error) {
	base := strings.TrimSuffix(strings.TrimSpace(os.Getenv("MY_PG_URL")), "/")
	sk := strings.TrimSpace(os.Getenv("MY_PG_SECRET_KEY"))
	if base == "" || sk == "" {
		return readPG{}, fmt.Errorf("缺少 MY_PG_URL / MY_PG_SECRET_KEY")
	}
	return readPG{base: base, sk: sk}, nil
}

func readHTTP() *http.Client {
	return &http.Client{Timeout: 15 * time.Second}
}

// ---------------------------------------------------------------- 小工具

func readLimit(q url.Values) int {
	raw := strings.TrimSpace(q.Get("limit"))
	if raw == "" {
		return readDefaultLimit
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return readDefaultLimit
	}
	if n > readMaxLimit {
		return readMaxLimit
	}
	return n
}

// readCleanTerm 剔除会破坏 PostgREST 查询语法的字符（* % " \ 逗号 括号），并截断长度。
func readCleanTerm(raw string) string {
	term := strings.TrimSpace(raw)
	if term == "" {
		return ""
	}
	term = strings.NewReplacer(`"`, "", `\`, "", "*", "", "%", "", ",", " ", "(", " ", ")", " ").Replace(term)
	if rs := []rune(term); len(rs) > readMaxQueryRune {
		term = strings.TrimSpace(string(rs[:readMaxQueryRune]))
	}
	return term
}

// readCursorClause 把「published_at|id」游标翻成 PostgREST 的复合游标条件。
func readCursorClause(cursor string) (string, error) {
	parts := strings.SplitN(cursor, "|", 2)
	if len(parts) != 2 {
		return "", fmt.Errorf("游标格式不正确")
	}
	published, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return "", fmt.Errorf("游标时间戳无效")
	}
	id := parts[1]
	if id == "" {
		return "", fmt.Errorf("游标缺少文章 id")
	}
	return fmt.Sprintf("or=(published_at.lt.%d,and(published_at.eq.%d,id.lt.%s))", published, published, id), nil
}

func readAddFilter(params url.Values, filter string) {
	idx := strings.Index(filter, "=")
	if idx <= 0 {
		return
	}
	params.Add(filter[:idx], filter[idx+1:])
}

func readHasTagFilter(where []string) bool {
	for _, f := range where {
		if strings.HasPrefix(f, "article_tags.tag=") {
			return true
		}
	}
	return false
}

func readCountRows(conf readPG, table string, params url.Values) int {
	rows, _, err := readSelectRaw(conf, table, params.Encode())
	if err != nil {
		return 0
	}
	return len(rows)
}

func readISO(unix *int64) any {
	if unix == nil {
		return nil
	}
	return time.Unix(*unix, 0).UTC().Format(time.RFC3339)
}

// readBeijingDay 产出前端 day_group 需要的「北京日期」YYYY-MM-DD。
func readBeijingDay(unix int64) string {
	return time.Unix(unix, 0).In(time.FixedZone("CST", 8*3600)).Format("2006-01-02")
}

func readClip(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n])
}

func readOK(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=60, s-maxage=300")
	_ = json.NewEncoder(w).Encode(v)
}

func readFail(w http.ResponseWriter, code int, errCode, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"code": errCode, "message": message},
	})
}
