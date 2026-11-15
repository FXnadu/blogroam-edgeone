package oauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"blogroam/core/usecase/account"
)

const (
	defaultAuthorizeURL = "https://github.com/login/oauth/authorize"
	defaultTokenURL     = "https://github.com/login/oauth/access_token"
	defaultUserURL      = "https://api.github.com/user"
	defaultEmailsURL    = "https://api.github.com/user/emails"
	defaultTimeout      = 5 * time.Second
	maxBodyBytes        = 1 << 20 // 1MB，防止异常响应体拖垮进程
)

// Client 是 GitHub OAuth 授权码客户端（state + PKCE、固定 redirect_uri）。
// 单请求带超时熔断、不重试；token 与 client_secret 不进日志、不进错误文本。
type Client struct {
	clientID     string
	clientSecret string
	redirectURI  string
	httpClient   *http.Client
	authorizeURL string
	tokenURL     string
	userURL      string
	emailsURL    string
}

// 编译期断言：实现 account.GitHubClient 窄接口。
var _ account.GitHubClient = (*Client)(nil)

// Option 是构造选项（测试可注入 httptest 站点地址 / 自定义 http.Client）。
type Option func(*Client)

// WithHTTPClient 覆盖 HTTP 客户端；默认自带 5s 超时。
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) {
		if h != nil {
			c.httpClient = h
		}
	}
}

// WithEndpoints 覆盖 GitHub 端点（本地 httptest 注入用；生产不调用）。
func WithEndpoints(authorize, token, user, emails string) Option {
	return func(c *Client) {
		if authorize != "" {
			c.authorizeURL = authorize
		}
		if token != "" {
			c.tokenURL = token
		}
		if user != "" {
			c.userURL = user
		}
		if emails != "" {
			c.emailsURL = emails
		}
	}
}

// New 构造 GitHub 客户端；凭据缺失时由 Configured() 报告，不 panic。
func New(clientID, clientSecret, redirectURI string, opts ...Option) *Client {
	c := &Client{
		clientID:     strings.TrimSpace(clientID),
		clientSecret: strings.TrimSpace(clientSecret),
		redirectURI:  strings.TrimSpace(redirectURI),
		httpClient:   &http.Client{Timeout: defaultTimeout},
		authorizeURL: defaultAuthorizeURL,
		tokenURL:     defaultTokenURL,
		userURL:      defaultUserURL,
		emailsURL:    defaultEmailsURL,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Configured 报告凭据是否齐备；缺失时 /auth/github/start 返回明确错误而非 panic。
func (c *Client) Configured() bool {
	return c.clientID != "" && c.clientSecret != "" && c.redirectURI != ""
}

// AuthURL 构造授权页地址（S256 PKCE、固定 redirect_uri，不接受请求参数覆盖）。
func (c *Client) AuthURL(state, codeChallenge string) string {
	q := url.Values{}
	q.Set("client_id", c.clientID)
	q.Set("redirect_uri", c.redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	q.Set("scope", "read:user user:email")
	sep := "?"
	if strings.Contains(c.authorizeURL, "?") {
		sep = "&"
	}
	return c.authorizeURL + sep + q.Encode()
}

// Exchange 用 code + PKCE verifier 换 token，再取 /user 身份。
// 失败按 account.ErrOAuthRejected（GitHub 明确拒绝 / code 失效）/
// account.ErrOAuthUnavailable（网络 / 超时 / 限流）分类，供用例映射
// E-04-03 与 E-04-04；token 不进日志、不进错误文本。
func (c *Client) Exchange(ctx context.Context, code, verifier string) (*account.GitHubIdentity, error) {
	token, err := c.exchangeToken(ctx, code, verifier)
	if err != nil {
		return nil, err
	}
	return c.fetchIdentity(ctx, token)
}

func (c *Client) exchangeToken(ctx context.Context, code, verifier string) (string, error) {
	form := url.Values{}
	form.Set("client_id", c.clientID)
	form.Set("client_secret", c.clientSecret)
	form.Set("code", code)
	form.Set("redirect_uri", c.redirectURI)
	form.Set("code_verifier", verifier)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("%w: build token request: %v", account.ErrOAuthUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "BlogRoam/0.1")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: token endpoint: %v", account.ErrOAuthUnavailable, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return "", fmt.Errorf("%w: read token response: %v", account.ErrOAuthUnavailable, err)
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return "", fmt.Errorf("%w: token endpoint status %d", account.ErrOAuthUnavailable, resp.StatusCode)
	}
	var tr struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := json.Unmarshal(body, &tr); err != nil {
		return "", fmt.Errorf("%w: decode token response: %v", account.ErrOAuthUnavailable, err)
	}
	// 不把响应体 / token / secret 写进错误文本（X-04 S-07）。
	if tr.Error != "" || tr.AccessToken == "" || resp.StatusCode >= 400 {
		return "", fmt.Errorf("%w: token endpoint rejected (status=%d)", account.ErrOAuthRejected, resp.StatusCode)
	}
	return tr.AccessToken, nil
}

func (c *Client) fetchIdentity(ctx context.Context, token string) (*account.GitHubIdentity, error) {
	var u struct {
		ID        json.Number `json:"id"`
		Login     string      `json:"login"`
		Email     string      `json:"email"`
		AvatarURL string      `json:"avatar_url"`
	}
	if err := c.getJSON(ctx, c.userURL, token, &u); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(u.ID.String())
	if id == "" || strings.TrimSpace(u.Login) == "" {
		return nil, fmt.Errorf("%w: /user missing id or login", account.ErrOAuthRejected)
	}
	email := strings.TrimSpace(u.Email)
	if email == "" {
		email = c.primaryEmail(ctx, token)
	}
	// F-04 v0.9：GitHub 头像作为空头像账号的默认值；只接受 http(s)，
	// 异常值直接丢弃，不影响登录。
	avatar := strings.TrimSpace(u.AvatarURL)
	if !isHTTPURL(avatar) {
		avatar = ""
	}
	return &account.GitHubIdentity{ID: id, Login: u.Login, Email: email, AvatarURL: avatar}, nil
}

func isHTTPURL(raw string) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// primaryEmail 在 /user 未公开邮箱时取已验证的主邮箱；失败不影响登录
// （github_id 非空即可满足 C-01），返回空串由用例走「纯 GitHub 账号」。
func (c *Client) primaryEmail(ctx context.Context, token string) string {
	var list []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := c.getJSON(ctx, c.emailsURL, token, &list); err != nil {
		return ""
	}
	for _, e := range list {
		if e.Primary && e.Verified {
			return e.Email
		}
	}
	return ""
}

func (c *Client) getJSON(ctx context.Context, endpoint, token string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("%w: build api request: %v", account.ErrOAuthUnavailable, err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "BlogRoam/0.1")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: api request: %v", account.ErrOAuthUnavailable, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return fmt.Errorf("%w: read api response: %v", account.ErrOAuthUnavailable, err)
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return fmt.Errorf("%w: api status %d", account.ErrOAuthUnavailable, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("%w: api rejected (status=%d)", account.ErrOAuthRejected, resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%w: decode api response: %v", account.ErrOAuthUnavailable, err)
	}
	return nil
}
