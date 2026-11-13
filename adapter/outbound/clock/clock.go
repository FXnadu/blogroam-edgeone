// Package clock 提供系统时钟（实现 port.Clock），便于测试注入假时钟。
package clock

import "time"

// SystemClock 读取真实系统时间。
type SystemClock struct{}

// 编译期断言：实现 port.Clock。
var _ interface{ Now() time.Time } = SystemClock{}

// New 返回系统时钟。
func New() *SystemClock { return &SystemClock{} }

// Now 返回当前时间。
func (SystemClock) Now() time.Time { return time.Now() }
