// Command crawl 是组合根 B 的独立构建入口：装配同一套核心，跑一轮抓取后退出。
//
// 与 cmd/serve 的装配差异只有一处：**不注册发信 worker、不注入 port.Notifier**
// （F-11 / 结构 §7），因此 crawl 进程结构上不可能发起邮件 I/O。由 systemd timer
// 每小时触发一次进程（选型 2.4）。装配逻辑集中在 internal/app.RunCrawl，
// 与统一入口 cmd/blogfeed 共用同一份手写装配。
package main

import (
	"fmt"
	"os"

	"blogroam/internal/app"
)

func main() {
	if err := app.RunCrawl(); err != nil {
		fmt.Fprintf(os.Stderr, "crawl: %v\n", err)
		os.Exit(1)
	}
}
