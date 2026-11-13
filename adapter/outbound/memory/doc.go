// Package memory 是 driven 适配器：进程内同步分发的 EventBus（零额外进程，结构 §8）
// 与 API 响应 LRU 缓存（T-3.6：有上限 LRU + 短 TTL，crawl 成功后按天 / tag 前缀失效）。
// 骨架阶段（T-1.1）仅占位；EventBus 见 T-1.2 / T-1.3，缓存见 T-3.6。
package memory
