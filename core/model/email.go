package model

import (
	"net/mail"
	"strings"
)

// ValidEmail 是全站唯一的邮箱格式校验口径：F-04 的登录申请与 F-15 的反馈
// 联系方式都必须走它。用 net/mail 解析并拒绝「显示名 <addr>」形态，要求
// 域名含点，避免把明显非邮箱的字符串当成合法地址。
//
// 上移到 core/model 的原因（结构 §2 铁律 3）：account 与 feedback 是互不
// import 的能力包，而这条校验是安全相关的，两份副本必然漂移。
func ValidEmail(email string) bool {
	if email == "" || len(email) > 254 || strings.ContainsAny(email, "\r\n") {
		return false
	}
	a, err := mail.ParseAddress(email)
	if err != nil || a.Address != email || a.Name != "" {
		return false
	}
	i := strings.LastIndexByte(email, '@')
	return i > 0 && strings.Contains(email[i+1:], ".")
}
