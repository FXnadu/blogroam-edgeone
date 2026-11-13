package model

// Tag 是文章自带 tag 的原样值（F-2.5：唯一来源是 feed 条目自带 category/tag；
// 不做自动打标、不做同义归一、不做后台合并；博客维度 tag 由文章聚合派生，不落库）。
type Tag string
