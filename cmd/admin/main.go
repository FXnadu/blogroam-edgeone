// Command admin 是运维命令的独立构建入口：把 os.Args[1:] 透传给
// internal/app.RunAdmin 完成装配后调 cli.Run。等价于统一入口 cmd/blogfeed
// 分发到运维子命令的那条路径；三个独立二进制与统一入口共用同一份装配。
package main

import (
	"fmt"
	"os"

	"blogroam/internal/app"
)

func main() {
	if err := app.RunAdmin(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "admin: %v\n", err)
		os.Exit(1)
	}
}
