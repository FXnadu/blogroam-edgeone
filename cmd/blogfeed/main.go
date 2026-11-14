// Command blogfeed 是统一入口：单一二进制按 os.Args[1] 分发到三个组合根，
// 使 deploy/ 与 deploy/systemd/ 的 service/timer 所假定的
// `/usr/local/bin/blogfeed serve|crawl|backup …` 形态真实可用。
//
// 分发只做「选组合根 + 透传参数」，装配全部在 internal/app（结构 §7：手写装配、
// 不引入 DI 框架）。三个独立二进制 cmd/serve、cmd/crawl、cmd/admin 仍可单独构建，
// 与统一入口共用同一份装配，行为完全一致。
package main

import (
	"fmt"
	"os"

	"blogroam/internal/app"
)

const usage = `blogfeed · 博客漫游统一入口（单一二进制，按子命令分发）

用法:
  blogfeed serve                       常驻进程：HTTP + 发信 worker + API 响应缓存
  blogfeed crawl                       跑一轮抓取后退出（不注册发信 worker）
  blogfeed migrate up|down [to]|status 迁移管理（down 之后不会被自动推回）
  blogfeed add-source <name> <site_url> <feed_url>
  blogfeed backup [dir]                一致性快照（VACUUM INTO；参数是目录）
  blogfeed verify-backup <快照文件>
  blogfeed verify-source <blog_id> [feed_url]
  blogfeed retry <blog_id>
  blogfeed list-abnormal
  blogfeed edit <blog_id> <field> <value>
  blogfeed set-role <user_id> <blogger|admin>

serve / crawl / 运维子命令分别复用 cmd/serve、cmd/crawl、cmd/admin 的同一套装配
（internal/app）；三个独立二进制仍可单独构建。`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "blogfeed: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("缺少子命令")
	}
	// 运维子命令集合与 adapter/inbound/cli.Run 的 switch 保持一致；新增运维子命令
	// 时需同步此 case 列表，否则会被当作未知子命令而打印本入口 usage。
	switch args[0] {
	case "serve":
		return app.RunServe()
	case "crawl":
		return app.RunCrawl()
	case "migrate", "backup", "verify-backup", "add-source", "verify-source", "retry", "list-abnormal", "edit", "set-role":
		// 透传完整 args（含子命令名），等价于 cmd/admin 的 os.Args[1:]：
		// 这样 RunAdmin 内「args[0] != migrate 才自动 MigrateUp」的判断保持不变。
		return app.RunAdmin(args)
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("未知子命令 %q", args[0])
	}
}
