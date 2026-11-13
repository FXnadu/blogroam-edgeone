// Package event 只放领域事件类型：Event 接口与具体事件。
// Publisher / Subscriber / EventBus 一律定义在 core/port/event.go，本包不重复定义
//（结构 §6 要点）。载荷只放 ID 与基本字段，不引用任何 usecase 包类型（结构 §4.1）。
package event

import "time"

// Event 是领域事件接口；事件名用于 Subscribe 注册。
type Event interface {
	Name() string
}

// ArticleDiscovered：抓取入库一篇新文章（ingest 发布；F-10）。
type ArticleDiscovered struct {
	ArticleID string
	SourceID  string
	At        time.Time
}

// Name 事件名。
func (ArticleDiscovered) Name() string { return "article_discovered" }

// SourceBecameUnhealthy：源转入异常（health 发布；F-07）。
type SourceBecameUnhealthy struct {
	SourceID            string
	ConsecutiveFailures int
}

// Name 事件名。
func (SourceBecameUnhealthy) Name() string { return "source_became_unhealthy" }

// ClaimVerified：认领验证通过（claim 用例发布；F-05）。
type ClaimVerified struct {
	BlogID      string
	PrincipalID string
}

// Name 事件名。
func (ClaimVerified) Name() string { return "claim_verified" }
