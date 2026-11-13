// Package rss 是 driven 适配器：gofeed universal parser + 共用 HTTP 客户端
//（ETag / If-Modified-Since + 304、gzip、UA、robots、响应体上限、重定向上限、
// SSRF 白名单——X-04 S-01，全站唯一外呼客户端，禁止各功能另写一份）。
// 骨架阶段（T-1.1）仅占位；实现见 T-2.6 / T-2.9 / T-2.10（gofeed 依赖随 T-2.6 引入）。
package rss
