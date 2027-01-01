package mail

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/wneessen/go-mail"

	"blogroam/core/model"
	"blogroam/core/port"
	applog "blogroam/platform/log"
)

// SmtpOptions 是 SMTP 发信器的构造参数（Q-09 落地；凭据经 X-05 环境注入，
// secret 不硬编码不进 Git，X-04 S-07）。
type SmtpOptions struct {
	Host     string
	Port     int // ≤0 取 465（隐式 SSL）
	Username string
	Password string
	From     string // 空 = Username（多数服务商要求 From 与账号一致）
	FromName string // 发件人显示名；空则不带名字
	// EmailTokenTTL 用于一次性令牌邮件文案里的有效期说明，与签发 TTL 同源。
	EmailTokenTTL time.Duration
	Logger        *slog.Logger
}

// SmtpNotifier 是 port.Notifier 的 SMTP 实现（wneessen/go-mail，选型 2.5）。
// worker 与端口不动；serve 组合根按 SmtpConfigured() 在本实现与 LogNotifier
// 之间选择注入（F-11 §6：换通道只换 mail 包实现）。
type SmtpNotifier struct {
	client   *mail.Client
	from     string
	fromName string
	ttl      time.Duration
	log      *slog.Logger
}

// 编译期断言：实现 port.Notifier。
var _ port.Notifier = (*SmtpNotifier)(nil)

// NewSmtpNotifier 构造。凭据不全直接报错（装配期暴露，不带病运行）；
// 本函数只做配置、不拨号，SMTP 连接在首次发送时建立。
func NewSmtpNotifier(opts SmtpOptions) (*SmtpNotifier, error) {
	if opts.Host == "" || opts.Username == "" || opts.Password == "" {
		return nil, fmt.Errorf("mail: smtp host/username/password 不能为空")
	}
	portNum := opts.Port
	if portNum <= 0 {
		portNum = 465
	}
	from := opts.From
	if from == "" {
		from = opts.Username
	}
	client, err := mail.NewClient(opts.Host,
		mail.WithPort(portNum),
		mail.WithSMTPAuth(mail.SMTPAuthLogin),
		mail.WithUsername(opts.Username),
		mail.WithPassword(opts.Password),
		mail.WithSSL(),
		mail.WithTimeout(10*time.Second),
	)
	if err != nil {
		return nil, fmt.Errorf("mail: new smtp client: %w", err)
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	return &SmtpNotifier{client: client, from: from, fromName: opts.FromName,
		ttl: opts.EmailTokenTTL, log: log}, nil
}

// Send 渲染并发送一封纯文本邮件。日志只记 outbox_id / kind，不记收件人
// 明文与正文（X-03 §5 / X-04 S-07；脱敏复用 lognotifier 的口径）。
func (n *SmtpNotifier) Send(ctx context.Context, m *model.OutboxMessage) error {
	if m == nil {
		return fmt.Errorf("mail: send nil message")
	}
	to, err := n.address(ctx, m)
	if err != nil {
		return err
	}
	subject, body, err := renderMessage(m, n.ttl)
	if err != nil {
		return err
	}
	msg := mail.NewMsg()
	var ferr error
	if n.fromName != "" {
		ferr = msg.FromFormat(n.fromName, n.from)
	} else {
		ferr = msg.From(n.from)
	}
	if ferr != nil {
		return fmt.Errorf("mail: set from: %w", ferr)
	}
	if err := msg.To(to); err != nil {
		return fmt.Errorf("mail: set to: %w", err)
	}
	msg.Subject(subject)
	msg.SetBodyString(mail.TypeTextPlain, body)
	if err := n.client.DialAndSendWithContext(ctx, msg); err != nil {
		return fmt.Errorf("mail: smtp send: %w", err)
	}
	return nil
}

// address 解析收件人地址：v0.3 去账号后只接受 email:<addr>（校验含 @）；
// user:<id> 随账号表一并作废，不再有站内收件人。
func (n *SmtpNotifier) address(_ context.Context, m *model.OutboxMessage) (string, error) {
	if addr, ok := strings.CutPrefix(m.Recipient, "email:"); ok {
		if !strings.Contains(addr, "@") {
			return "", fmt.Errorf("mail: invalid recipient %s", maskRecipient(m.Recipient))
		}
		return addr, nil
	}
	return "", fmt.Errorf("mail: unsupported recipient %s", maskRecipient(m.Recipient))
}

// renderMessage 按 kind 渲染纯文本邮件。模板变量来自 payload（X-02：payload
// 不含 token 明文——一次性令牌邮件的 link 是 F-11 §3 登记的例外，subject
// 不含 token / 邮箱 / 用户自填文本）。
// 不可渲染的 payload 返回错误，worker 按退避重试并最终留痕（E-11-07）。
func renderMessage(m *model.OutboxMessage, ttl time.Duration) (subject, body string, err error) {
	vars := map[string]any{}
	if m.Payload != "" {
		if err := json.Unmarshal([]byte(m.Payload), &vars); err != nil {
			return "", "", fmt.Errorf("mail: parse payload (kind=%s): %w", m.Kind, err)
		}
	}
	str := func(key string) string { s, _ := vars[key].(string); return s }
	minutes := int(ttl / time.Minute)
	if minutes <= 0 {
		minutes = 15
	}
	switch m.Kind {
	case model.OutboxKindClaimResult:
		subject = "博客漫游 · 博客认领审核结果"
		body = "你的博客认领申请" + verdictOf(vars) + "。\n" +
			"申请编号：" + str("claim_id") + "\n" +
			reasonLine(str("reason")) + "\n—— 博客漫游 BlogRoam"
	case model.OutboxKindSubmissionResult:
		subject = "博客漫游 · 博客入驻审核结果"
		body = "你的博客入驻申请" + verdictOf(vars) + "。\n" +
			"博客：" + str("blog_name") + "\n" +
			reasonLine(str("reason")) + "\n—— 博客漫游 BlogRoam"
	case model.OutboxKindSourceUnhealthy:
		subject = "博客漫游 · 你的博客源抓取异常"
		body = fmt.Sprintf(`「%s」的 feed 近期连续抓取失败，已被标记为异常源。

Feed：%s
原因：%s

恢复后会自动重新抓取，无需处理；若 feed 地址已变更，请通过博客编辑链接更新。

—— 博客漫游 BlogRoam`, str("blog_name"), str("feed_url"), str("reason"))
	case model.OutboxKindSourceRecovered:
		subject = "博客漫游 · 你的博客源已恢复"
		body = fmt.Sprintf(`「%s」的 feed 已恢复抓取。

Feed：%s

—— 博客漫游 BlogRoam`, str("blog_name"), str("feed_url"))
	case model.OutboxKindBugReport:
		// F-15：方向与前五种相反——这封是「访客 → 站方邮箱」，收件人取
		// FEEDBACK_TO_EMAIL。正文含用户自填原文，是 F-11 §4「payload 不含正文」
		// 登记的例外之一；subject 只用服务端生成的编号与白名单类别标签，
		// 用户文本一律不进头部（X-04 S-06）。
		subject = "博客漫游 · 问题反馈 · " + str("category_label") + " #" + str("feedback_id")
		body = fmt.Sprintf(`你收到这封邮件，是因为有人在「博客漫游」提交了问题反馈。

编号：%s
类别：%s
提交时间：%s
页面：%s
联系方式：%s

正文：
%s

浏览器：%s

回信时请带上上面的编号，方便对上这条反馈。

—— 博客漫游 BlogRoam`,
			str("feedback_id"), str("category_label"), formatBeijing(vars["created_at"]),
			orPlaceholder(str("page_url"), "未填"),
			orPlaceholder(str("contact"), "未留（匿名反馈）"),
			str("content"), orPlaceholder(str("user_agent"), "未知"))
	case model.OutboxKindEmailVerify, model.OutboxKindEditLink:
		// v0.3 邮箱一次性令牌：payload 的 link 含明文 token，是 F-11 §3
		// 「绑定凭证 link」同类登记例外；subject 只放固定文案，不含 token、
		// 不含邮箱、不含用户自填文本（X-04 S-06）。
		link := str("link")
		if link == "" {
			return "", "", fmt.Errorf("mail: %s payload missing link", m.Kind)
		}
		if m.Kind == model.OutboxKindEmailVerify {
			subject = "博客漫游 · 邮箱验证链接（" + strconv.Itoa(minutes) + " 分钟内有效）"
			body = fmt.Sprintf(`你收到这封邮件，是因为有人在「博客漫游」用这个邮箱申请验证身份。

点击下方链接继续：

%s

· 链接 %d 分钟内有效，且只能使用一次
· 若不是你本人操作，忽略这封邮件即可，不会有任何变更

—— 博客漫游 BlogRoam`, link, minutes)
		} else {
			subject = "博客漫游 · 博客编辑链接（" + strconv.Itoa(minutes) + " 分钟内有效）"
			body = fmt.Sprintf(`你收到这封邮件，是因为有人在「博客漫游」申请管理这个邮箱名下的博客。

点击下方链接进入编辑：

%s

· 链接 %d 分钟内有效，且只能使用一次，且只能操作链接绑定的那一个博客
· 若不是你本人操作，忽略这封邮件即可

—— 博客漫游 BlogRoam`, link, minutes)
		}
	case model.OutboxKindEmailApply:
		// 邮件提交入驻：方向与 bug_report 相同（访客 → 站方邮箱）。
		// subject 只放服务端生成的编号，用户文本一律不进头部（X-04 S-06）。
		// 正文是用户在页面大文本框里写的原文，后端不解析、不改写。
		subject = "博客漫游 · 博客入驻申请 · #" + str("application_id")
		body = fmt.Sprintf(`你收到这封邮件，是因为有人在「博客漫游」通过邮件提交了博客入驻申请。

编号：%s
提交时间：%s

申请原文：
%s

浏览器：%s

下一步：从原文中核对联系邮箱、博客名称、站点地址与 Feed 地址，按既有归属验证流程引导申请人，通过后收录。
回信时请带上上面的编号，方便对上这条申请。

—— 博客漫游 BlogRoam`,
			str("application_id"), formatBeijing(vars["created_at"]),
			str("content"), orPlaceholder(str("user_agent"), "未知"))
	default:
		return "", "", fmt.Errorf("mail: unsupported outbox kind: %s", m.Kind)
	}
	return subject, body, nil
}

func verdictOf(vars map[string]any) string {
	if a, _ := vars["approve"].(bool); a {
		return "已通过"
	}
	return "未通过"
}

func reasonLine(reason string) string {
	if reason == "" {
		return ""
	}
	return "原因：" + reason + "\n"
}

// orPlaceholder 给纯文本邮件里的选填字段一个兜底文案，避免出现空值行。
func orPlaceholder(v, placeholder string) string {
	if strings.TrimSpace(v) == "" {
		return placeholder
	}
	return v
}

// formatBeijing 把 payload 里的 unix 秒渲染成北京时间（X-02 §1.2；时区口径
// 取 platform/log.Beijing，与日志 ts、API 时间输出同源，不在本包再写一份）。
// encoding/json 把数字解成 float64，这里按整数秒处理；缺失或为 0 时明确写
// 「未知」，不拿 1970 冒充一个真实时间。
func formatBeijing(v any) string {
	sec, _ := v.(float64)
	if sec <= 0 {
		return "未知"
	}
	return time.Unix(int64(sec), 0).In(applog.Beijing()).Format("2006-01-02 15:04")
}
