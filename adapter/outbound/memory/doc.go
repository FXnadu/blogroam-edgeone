// Package memory 是 driven 适配器，当前含两件进程内设施（零额外进程）：
//   - EventBus：同步分发的事件总线（结构 §8 / T-1.2，实现见 eventbus.go）；
//   - Cache：API 响应缓存（T-3.6 / F-12——有上限 LRU + 短 TTL + 按前缀失效，
//     实现见 cache.go）。只在 cmd/serve 组合根构造；跨进程失效由 serve 侧
//     轮询 crawl_runs 水位后执行（F-12 §6），crawl 进程不持有缓存实例。
package memory
