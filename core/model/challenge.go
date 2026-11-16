package model

import (
	"crypto/rand"
	"encoding/hex"
)

// ChallengeTokenPrefix 是归属验证凭证的统一前缀（X-04 S-02 例外口径）。
const ChallengeTokenPrefix = "BR-"

// NewChallengeToken 生成一次性归属凭证（F-05 §6 / F-06 §7 共用同一格式）。
//
// 认领与入驻两条链路都要签发 challenge，格式必须只有一个定义处，否则
// 前台提示文案与服务端判定会各自漂移；故与 UserRecipient 同例上移到 model，
// 由各 usecase 薄封装后使用。明文存储、仅本人可见是既定例外（X-04 S-02）。
func NewChallengeToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("model: crypto/rand unavailable: " + err.Error())
	}
	return ChallengeTokenPrefix + hex.EncodeToString(b[:])
}
