// Package rss 是 driven 适配器：gofeed universal parser + 共用 HTTP 客户端
// （ETag / If-Modified-Since + 304、gzip、UA、robots、响应体上限、重定向上限、
// SSRF 白名单——X-04 S-01，全站唯一外呼客户端，禁止各功能另写一份）。
//
// 实现：T-2.6 解析 / T-2.9 HTTP 策略 / T-2.10 SSRF（后端 B，第 1 周草稿
// drafts/rssadapter 合入）。对外只暴露两个入口：
//   - NewClient(Options)：纯 HTTP 策略客户端（Robots/304/上限/白名单）；
//   - NewFetcher(FetcherOptions)：实现 core/port.FeedFetcher —— 抓取+解析
//     一步到位，产出 port.FetchedItem 领域形态。
//
// 分层：ssrf.go / client.go / robots.go（T-2.9+T-2.10）不依赖 core；
// adapter.go（Fetch 端口实现）与 parse.go（T-2.6 映射）在包内衔接 core/port。
// 304 以空 Items + nil error 表达（F-07 E-07-10：不计失败）。
package rss
