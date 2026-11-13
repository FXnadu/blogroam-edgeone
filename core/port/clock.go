package port

import "time"

// Clock 是时钟端口：用例不直接调 time.Now，便于测试注入假时钟
// （适配实现在 adapter/outbound/clock）。
type Clock interface {
	Now() time.Time
}
