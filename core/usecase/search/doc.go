// Package search 承载标题搜索与 tag 精确筛选：近 1 年范围裁剪、结果上限、
// 关键词最短长度、接口限流（F-02；LIKE 前导通配符性能口径见选型 2.7）。
// 已实现（T-3.3）：search.New(repo) 装配于 cmd/serve，查询范围裁剪、
// 关键词校验与结果上限由用例 + repository + HTTP 层共同落地（F-02）。
package search
