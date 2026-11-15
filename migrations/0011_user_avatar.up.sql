-- F-04 v0.9 账号头像（v0.10 起只由 GitHub 带入，不再提供手动填写入口）。
-- 只存 GitHub /user 返回的 avatar_url；本站不接收、不存储图片文件
-- （隐私口径见 /privacy 第 03 节）。NULL / 空串 = 没有头像，前端回落到昵称首字。
ALTER TABLE users ADD COLUMN avatar_url TEXT;
