// Command serve 是组合根 A 的独立构建入口：装配全部适配器与用例，启动 HTTP
// 服务、后台发信 worker 与 API 响应缓存。
//
// 装配逻辑集中在 internal/app.RunServe，与统一入口 cmd/blogfeed 及另两个独立
// 二进制共用同一份手写装配（结构 §7）。本文件只保留 main 薄壳与进程退出语义。
package main

import (
	"fmt"
	"os"

	"blogroam/internal/app"
)

func main() {
	if err := app.RunServe(); err != nil {
		// 配置或启动失败时结构化日志可能不可用，回落 stderr 一行。
		fmt.Fprintf(os.Stderr, "serve: %v\n", err)
		os.Exit(1)
	}
}
