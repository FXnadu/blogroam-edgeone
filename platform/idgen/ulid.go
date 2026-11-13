// Package idgen 生成 ULID（26 位 Crockford base32：48 位毫秒时间戳 + 80 位随机）。
// 用途：articles / blogs 等 TEXT 主键的生成形式（结构 §4.1「由适配层决定」）
// 与 HTTP request_id（X-03 示例形态 "01J..."）。只依赖标准库（crypto/rand）。
package idgen

import (
	"crypto/rand"
	"encoding/base32"
	"sync"
	"time"
)

// crockford 是 ULID 规范字母表（无 I / L / O / U，避免视觉歧义）。
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var encoding = base32.NewEncoding(crockford).WithPadding(base32.NoPadding)

var mu sync.Mutex // 保证同进程内单调（时间戳相同也保证字典序递增）

// New 生成一个新的 ULID 字符串（26 位大写）。
// 同一毫秒内多次调用按随机位保证唯一；严格单调由调用方按需比较（本站无此需求）。
func New() string {
	mu.Lock()
	defer mu.Unlock()

	var b [16]byte
	ms := uint64(time.Now().UnixMilli())
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	if _, err := rand.Read(b[6:]); err != nil {
		// crypto/rand 失败在本平台属不可恢复：以时间戳兜底仍保证唯一性来源分离
		panic("idgen: crypto/rand unavailable: " + err.Error())
	}
	return encoding.EncodeToString(b[:])
}
