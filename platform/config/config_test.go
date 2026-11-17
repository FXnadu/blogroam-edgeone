package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

// setenvs 是测试辅助：批量设置环境变量并返回清理函数（Load 读取顺序中
// 环境变量优先级最高，见 X-05 §1）。
func setenvs(t *testing.T, kv map[string]string) func() {
	t.Helper()
	for k, v := range kv {
		os.Setenv(k, v)
	}
	return func() {
		for k := range kv {
			os.Unsetenv(k)
		}
	}
}

// TestLoadNewKeys 校验 v0.8 接线的 TIME_FUTURE_TOLERANCE / ALLOWED_PORTS：
// 默认值（24h / 80,443）、合法覆盖、坏值收敛到默认（口径与 X-01 limit 一致：
// 非法输入不让服务起不来，也不让单个坏值废掉整份 SSRF 白名单）。
func TestLoadNewKeys(t *testing.T) {
	t.Setenv("BLOGROAM_CONFIG", "")

	// 默认值。
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.TimeFutureTolerance != 24*time.Hour {
		t.Fatalf("TIME_FUTURE_TOLERANCE 默认应为 24h，得到 %v", c.TimeFutureTolerance)
	}
	if len(c.AllowedPorts) != 2 || c.AllowedPorts[0] != 80 || c.AllowedPorts[1] != 443 {
		t.Fatalf("ALLOWED_PORTS 默认应为 [80 443]，得到 %v", c.AllowedPorts)
	}

	// 合法覆盖：多端口（含空白）与自定义窗口。
	cleanup := setenvs(t, map[string]string{
		"TIME_FUTURE_TOLERANCE": "1h30m",
		"ALLOWED_PORTS":         " 80, 443 ,8080",
	})
	c, err = Load()
	cleanup()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.TimeFutureTolerance != 90*time.Minute {
		t.Fatalf("TIME_FUTURE_TOLERANCE=1h30m 应得 90m，得到 %v", c.TimeFutureTolerance)
	}
	if len(c.AllowedPorts) != 3 || c.AllowedPorts[2] != 8080 {
		t.Fatalf("ALLOWED_PORTS=80,443,8080 应得三端口，得到 %v", c.AllowedPorts)
	}

	// 坏值收敛：非法 duration → 24h；端口列表含非法项 → nil（由 rss 侧
	// WithAllowedPorts(nil) 取默认 [80 443]，不在 config 层部分采纳）。
	cleanup = setenvs(t, map[string]string{
		"TIME_FUTURE_TOLERANCE": "not-a-duration",
		"ALLOWED_PORTS":         "80,oops,443",
	})
	c, err = Load()
	cleanup()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.TimeFutureTolerance != 24*time.Hour {
		t.Fatalf("非法 TIME_FUTURE_TOLERANCE 应回落 24h，得到 %v", c.TimeFutureTolerance)
	}
	if c.AllowedPorts != nil {
		t.Fatalf("含非法项的 ALLOWED_PORTS 应回落 nil（rss 侧取默认），得到 %v", c.AllowedPorts)
	}
}

// TestFeedbackToDefault 锁定「本站唯一联系邮箱」的后端默认值；前端同址常量在
// web/src/lib/legal.ts，两边一起改。
func TestFeedbackToDefault(t *testing.T) {
	t.Setenv("BLOGROAM_CONFIG", "")
	t.Setenv("FEEDBACK_TO_EMAIL", "")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.FeedbackTo != "hello@blogroam.com" {
		t.Fatalf("FEEDBACK_TO_EMAIL 默认值 = %q，want hello@blogroam.com", c.FeedbackTo)
	}
}

// TestValidate 覆盖生产启动校验：production 缺任一必填项都拒绝启动；
// development 显式豁免；非法 APP_ENV 不被当成 development 放行。
func TestValidate(t *testing.T) {
	valid := func() *Config {
		return &Config{
			AppEnv:            AppEnvProduction,
			PublicBaseURL:     "https://blogroam.sumora.cn",
			OAuthClientID:     "client-id",
			OAuthClientSecret: "client-secret",
			OAuthRedirectURI:  "https://blogroam.sumora.cn/api/v1/auth/github/callback",
			CookieSecure:      true,
			SmtpHost:          "smtp.qq.com",
			SmtpUsername:      "me@qq.com",
			SmtpPassword:      "auth-code",
			FeedbackTo:        DefaultFeedbackTo,
		}
	}

	if err := valid().Validate(); err != nil {
		t.Fatalf("完整生产配置应通过，得到 %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"缺 PUBLIC_BASE_URL", func(c *Config) { c.PublicBaseURL = "" }, "PUBLIC_BASE_URL"},
		{"PUBLIC_BASE_URL 非 https", func(c *Config) { c.PublicBaseURL = "http://blogroam.sumora.cn" }, "PUBLIC_BASE_URL"},
		{"PUBLIC_BASE_URL 尾斜杠", func(c *Config) { c.PublicBaseURL += "/" }, "PUBLIC_BASE_URL"},
		{"OAuth 缺一项", func(c *Config) { c.OAuthClientSecret = "" }, "OAUTH_CLIENT_SECRET"},
		{"OAuth 回调非 https", func(c *Config) { c.OAuthRedirectURI = "http://x/cb" }, "OAUTH_REDIRECT_URI"},
		{"OAuth 回调不在 PUBLIC_BASE_URL 下", func(c *Config) {
			c.OAuthRedirectURI = "https://blogroam.com/api/v1/auth/github/callback"
		}, "OAUTH_REDIRECT_URI"},
		{"COOKIE_SECURE=false", func(c *Config) { c.CookieSecure = false }, "COOKIE_SECURE"},
		{"缺 SMTP", func(c *Config) { c.SmtpPassword = "" }, "SMTP"},
		{"反馈收件邮箱非法", func(c *Config) { c.FeedbackTo = "not-an-email" }, "FEEDBACK_TO_EMAIL"},
	}
	for _, tc := range cases {
		c := valid()
		tc.mutate(c)
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s：应报含 %q 的错误，得到 %v", tc.name, tc.want, err)
		}
	}

	// development 是显式开关：本地 http + 未配 SMTP 都允许启动。
	dev := &Config{AppEnv: AppEnvDevelopment}
	if err := dev.Validate(); err != nil {
		t.Fatalf("development 应豁免生产校验，得到 %v", err)
	}

	// 拼写错误不能绕过校验。
	bad := valid()
	bad.AppEnv = "productionn"
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "APP_ENV") {
		t.Fatalf("非法 APP_ENV 应被拒绝，得到 %v", err)
	}
}
