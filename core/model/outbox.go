package model

// OutboxMessage 是通知用例与 serve 发信 worker 之间的稳定契约，
// 属跨组合根契约（结构 §4.1 例外条款），因此放 core/model 而非 usecase。
// 修改它要同时动 enqueue 与 send 两侧。
type OutboxMessage struct {
	ID          string
	Kind        OutboxKind
	RefID       string // 关联业务实体 id；可空；幂等键组成（C-13：NULL 视同空串）
	Recipient   string // "email:<小写地址>"（v0.3 去账号后仅邮件；X-02）
	Payload     string // JSON 原文；不含正文与 token 明文（F-11）
	Channel     OutboxChannel
	Status      OutboxStatus
	Attempts    int
	NextRetryAt int64  // unix 秒；0 = 无待重试
	LastError   string // 枚举化，不含密钥
	SentAt      int64
	CreatedAt   int64
}

// EmailRecipient 构造 "email:<小写地址>" 形式的收件人（去账号后博主通知按邮箱投递）。
// 邮箱须已小写归一（调用方保证）；与 UserRecipient 同为跨组合根契约，单点定义在此。
func EmailRecipient(email string) string { return "email:" + email }

// OutboxKind 枚举（X-02 §1.1）。
type OutboxKind string

const (
	OutboxKindMagicLink        OutboxKind = "magic_link"
	OutboxKindClaimResult      OutboxKind = "claim_result"
	OutboxKindSubmissionResult OutboxKind = "submission_result"
	OutboxKindSourceUnhealthy  OutboxKind = "source_unhealthy"
	OutboxKindSourceRecovered  OutboxKind = "source_recovered"
	// OutboxKindBugReport 是访客问题反馈的站方投递（F-15）。前五种是「站方发给
	// 用户」，这一种方向相反：收件人固定是站内邮箱（FEEDBACK_TO_EMAIL），
	// payload 带用户自填正文，是唯一允许在 payload 里放用户原文的类型。
	OutboxKindBugReport OutboxKind = "bug_report"
	// OutboxKindEmailApply 是通过邮件的博客入驻申请（免注册第二种提交方式）。
	// 与 bug_report 同方向：访客 → 站方邮箱，payload 带用户自填的博客资料。
	OutboxKindEmailApply OutboxKind = "email_apply"
	// 去账号后新增：邮箱验证令牌与编辑链接的投递（v0.3）。
	OutboxKindEmailVerify OutboxKind = "email_verify"
	OutboxKindEditLink    OutboxKind = "edit_link"
)

// OutboxChannel 枚举（需求第 8 节第 5 项：站内提示 + 关键节点邮件）。
type OutboxChannel string

const (
	OutboxChannelInbox OutboxChannel = "inbox"
	OutboxChannelEmail OutboxChannel = "email"
	OutboxChannelBoth  OutboxChannel = "both"
)

// OutboxStatus 枚举（F-11 §5）。
type OutboxStatus string

const (
	OutboxStatusPending OutboxStatus = "pending"
	OutboxStatusRetry   OutboxStatus = "retry"
	OutboxStatusSent    OutboxStatus = "sent"
	OutboxStatusFailed  OutboxStatus = "failed"
)
