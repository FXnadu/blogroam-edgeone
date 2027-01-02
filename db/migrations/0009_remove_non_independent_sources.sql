delete from sources where id in (
  '06GXB58D9K0W9QMEG0MH8AR55G',
  '06GXB58DJEM95K9WJTVF5CE1W8',
  '06GXB58EKZZ99CKTC2JFPXEJJC',
  '06GXB58E1J2C033FPDVQKYDXG4',
  '06GXB58FCPQX6JB0NAZBA7ZXK0',
  '06GXB58GZ9P49NRS2N19RMD5GR',
  '06GXB58F245TRQ0CP5TH4SCHZC',
  '06GYM16RZHW4PX2V0AKBY4BR7R',
  '06GXB58GG83TWM7954XTDYKQR8'
);

-- 0009：目录口径清理。这几个源不是「个人独立博客」——少数派(sSpai)是内容媒体、美团技术团队与 The GitHub Blog 是公司官方博客、
-- Rust Blog 是语言官方博客、Hacker News 是资讯聚合站，另四个（Daring Fireball / Julia Evans / The F Word / inessential）
-- 是英文个人博客。删源会按外键级联清掉它们的文章与标签。写成幂等的 delete，哪怕 0003/0007 的种子被重放也不会复活。
