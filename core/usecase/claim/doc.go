// Package claim 承载认领与复查：两种验证方式 + SingleOwnerPolicy 唯一认领人
// + 定期复查解除 + 结果通知（F-05 / T-4.3 / T-4.4 / T-4.6）。
// Claim 记录与验证状态机类型就近放在本包（结构 §4.1：能力专属模型），
// 唯一认领人判定走 port.OwnershipPolicy（F-05 §9）。实现见 claim.go。
package claim
