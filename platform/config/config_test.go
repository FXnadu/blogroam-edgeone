package config

import (
	"os"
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
