// Package timer 是 driving 适配器：只把「触发一轮」映射为 ingest 用例调用；
// 调度本身由 systemd timer 承担，本包不引入应用内调度库（结构 §4 / 选型 2.4）。
// 骨架阶段（T-1.1）仅占位；实现见 T-2.5。
package timer
