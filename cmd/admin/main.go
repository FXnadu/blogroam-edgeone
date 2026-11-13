// Command admin 是运维命令入口：复用 serve / crawl 的同一套装配（组合根），
// 不引入第三个组合根、不引入新边界（结构 §4 / §9）。
//
// 子命令集按 T-5.5 冻结：加源、验源、重抓、异常源列表、编辑资料、设置 role。
// 当前状态：migrate 已实现（T-1.5 显式迁移入口）；其余子命令已识别、未实现
//（月 1 无后台 UI 时的唯一运维路径）。
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"

	"blogroam/adapter/outbound/sqlite"
	"blogroam/platform/config"
	"blogroam/platform/log"
)

const usage = `blogroam admin · 运维命令

用法:
  admin migrate up                 推进全部未应用迁移（幂等；serve/crawl 启动时也会自动执行）
  admin migrate down [to]          回滚到版本 N（缺省 0 = 全部回滚；down 脚本配套见 X-02 §5）
  admin migrate status             查看已应用迁移与当前版本
  admin add-source <name> <site_url> <feed_url>   手动加源（不填 tag，F-8.1）—— T-5.5
  admin verify-source <blog_id>                   验证源可解析 —— T-5.5
  admin retry <blog_id>                           手动重试异常源 —— T-5.5
  admin list-abnormal                             异常源列表 —— T-5.5
  admin edit <blog_id> [name|site|description]    编辑资料（不含 tag）—— T-5.5
  admin set-role <user_id> <blogger|admin>         设置 role（Q-10 的 v1 落地）—— T-5.5

配置键见 docs/横切/X-05 第 1 节；标 T-5.5 的子命令骨架期返回未实现。
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "admin: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("缺少子命令")
	}

	// 三个子命令共用同一套装配：配置 + 结构化日志；随 T-5.5 扩展。
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	logger := log.New("admin", cfg.LogLevel)
	slog.SetDefault(logger)

	if args[0] == "migrate" {
		return runMigrate(cfg, logger, args[1:])
	}

	switch cmd, rest := args[0], args[1:]; cmd {
	case "add-source", "verify-source", "retry", "list-abnormal", "edit", "set-role":
		logger.Info("admin_skeleton_noop",
			"feature", "T-5.5",
			"command", cmd,
			"args", len(rest),
		)
		fmt.Printf("admin %s: 尚未实现（T-5.5）\n", cmd)
		return nil
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("未知子命令 %q", cmd)
	}
}

func runMigrate(cfg *config.Config, logger *slog.Logger, args []string) error {
	db, err := sqlite.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open db: %w", err)
	}
	defer db.Close()
	ctx := context.Background()

	switch {
	case len(args) == 1 && args[0] == "up":
		ran, err := db.MigrateUp(ctx, cfg.MigrationsDir)
		if err != nil {
			return err
		}
		logger.Info("admin_migrate_up", "feature", "T-1.5", "applied", fmt.Sprint(ran))
		fmt.Printf("已应用迁移：%v（空 = 已是最新）\n", ran)
		return nil

	case len(args) >= 1 && args[0] == "down":
		to := 0
		if len(args) >= 2 {
			to, err = strconv.Atoi(args[1])
			if err != nil {
				return fmt.Errorf("版本号必须是整数：%q", args[1])
			}
		}
		ran, err := db.MigrateDown(ctx, cfg.MigrationsDir, to)
		if err != nil {
			return err
		}
		logger.Info("admin_migrate_down", "feature", "T-1.5", "rolled_back", fmt.Sprint(ran), "to", to)
		fmt.Printf("已回滚迁移：%v（回滚到版本 %d）\n", ran, to)
		return nil

	case len(args) == 1 && args[0] == "status":
		applied, err := db.AppliedMigrations(ctx)
		if err != nil {
			return err
		}
		cur, err := db.CurrentVersion(ctx)
		if err != nil {
			return err
		}
		for v := 1; v <= cur; v++ {
			fmt.Printf("  %04d  %s\n", v, applied[v])
		}
		fmt.Printf("当前版本：%d（目录 %s）\n", cur, cfg.MigrationsDir)
		return nil

	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("migrate 需要 up | down [to] | status")
	}
}
