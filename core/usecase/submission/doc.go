// Package submission 承载入驻与审核流：同步自动检查 → 人工队列 → 通过即已认领
// （F-06 / T-4.1 / T-4.2 / T-4.6）。
// Submission 与审核状态机类型就近放在本包（结构 §4.1）。实现见 submission.go。
package submission
