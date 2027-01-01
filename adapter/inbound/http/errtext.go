// 接口错误成品文案（X-03 §1 的 `error.message`）的单一定义处。
//
// X-03 §1 把两件事分开：`code` 对外稳定、不随文案变化，`message` 是可直接展示的成品文案。
// 所以改措辞只改本文件，并同步登记该串的 F-xx / X-03 文档；调用点只留 status、code、details。
package httpapi

const (
	// E-02xx 搜索与筛选
	msgQueryTooShort = "关键词太短，请至少输入 2 个字符" // E-02-02

	// E-03xx 博客目录与详情
	msgBlogNotFound = "博客不存在"                 // E-03-01
	msgBlogTagLimit = "博客标签最多 6 个、单个不超过 40 字" // E-03-10 / E-08-02

	// E-04xx 账号与认证（F-04）
	msgEmailInvalid          = "请输入有效的邮箱地址"                                                                                         // E-04-05
	msgOAuthStateRejected    = "登录校验失败，请重新登录"                                                                                       // E-04-01 / E-04-02
	msgOAuthRejected         = "授权已失效，请重新登录"                                                                                        // E-04-03
	msgGitHubUnavailable     = "GitHub 暂时不可用，请稍后或用邮箱登录"                                                                             // E-04-04
	msgGitHubNotConfigured   = "GitHub 登录尚未配置，请稍后或用邮箱登录"                                                                            // E-04-04
	msgMagicTokenInvalid     = "验证码或链接已失效，请重新申请"                                                                                    // E-04-08
	msgMagicTokenExpired     = "验证码或链接已过期，请重新申请"                                                                                    // E-04-09
	msgLoginRequired         = "请先登录"                                                                                               // E-04-10
	msgIdentityConflictEmail = "该邮箱已注册为另一个账号，请先用邮箱登录，再到账号页绑定 GitHub"                                                                // E-04-16
	msgBindConflict          = "该 GitHub 或邮箱已经绑定在另一个账号上，无法直接绑定到当前账号。如果旧账号里没有要保留的内容：用它登录后在账号设置里注销，释放后再回来绑定；如果两个账号都有内容需要保留：请联系站长人工合并" // E-04-16
	msgBindAlready           = "当前账号已绑定该登录方式，无需重复绑定"                                                                                // E-04-17
	msgPasswordFailed        = "邮箱或密码不正确"                                                                                           // E-04-18，三种失败情形同口径防枚举
	msgPasswordWeak          = "密码长度需在 8 到 72 字节之间"                                                                                 // E-04-19
	msgPasswordWrong         = "当前密码不正确；忘记密码可先用邮箱验证码登录，再到账号设置重设"                                                                    // E-04-20
	msgDisplayNameInvalid    = "昵称需为 1 到 40 个字符"                                                                                    // E-04-21
	msgDeleteUnconfirmed     = "请先确认注销：重新勾选后再提交"                                                                                    // E-04-25
	msgLastAdmin             = "当前是最后一个管理员账号，无法自助注销；如确需注销，请先转移后台权限或联系站长"                                                            // E-04-26

	// E-05xx 博主认领（F-05）
	msgClaimMethodInvalid        = "验证方式非法"      // E-05-01
	msgClaimTaken                = "该博客已被认领"     // E-05-02
	msgClaimTargetMissing        = "博客不存在或已下架"   // E-05-03
	msgClaimNotFound             = "认领记录不存在"     // E-05-04
	msgClaimForbidden            = "无权操作该认领"     // E-05-04
	msgClaimStateConflict        = "当前状态不可执行该操作" // E-05-05
	msgClaimRejectReasonRequired = "拒绝必须填写原因"    // E-05-05
	msgClaimHandled              = "该认领已处理"      // E-05-05

	// E-06xx 博主入驻（F-06）
	msgSubmissionFieldsRequired        = "请填写有效的站点 / Feed 地址与博客名称"            // E-06-01
	msgOwnershipMethodInvalid          = "归属验证方式非法"                           // E-06-01
	msgAutoCheckFailed                 = "自动检查无法完成，请稍后重试"                     // E-06-02
	msgNoApplicationAccess             = "无权操作该申请"                            // E-06-04
	msgFeedDuplicateOrInReview         = "该 Feed 已在审核或已收录"                    // E-06-05
	msgApplicationStateLocked          = "当前状态不可修改"                           // E-06-06
	msgApplicationNotFound             = "申请不存在"                              // E-06-07
	msgApplicationRejectReasonRequired = "请填写拒绝原因"                            // E-06-07
	msgApplicationHandled              = "该申请已处理"                             // E-06-07
	msgDomainMismatch                  = "站点与 Feed 地址不属于同一域名，请改成同域 Feed 后再提交" // E-06-12
	msgOwnershipUnverified             = "该申请尚未完成归属验证，不能通过审核"                 // E-06-13
	msgOwnershipFetchFailed            = "归属验证抓取失败，请稍后重试"                     // E-06-14

	// E-07xx Feed 自改与源健康（F-07）
	msgNoBlogAccess      = "无权操作该博客"         // E-07-01
	msgAddressNotAllowed = "该地址不允许"          // E-07-02
	msgNewFeedUnparsable = "新地址无法解析，原地址保持不变" // E-07-03
	msgSourceNotFound    = "源不存在"            // E-07-07

	// E-08xx 管理员后台（F-08）
	msgForbidden               = "无权访问"                                   // E-08-01
	msgBlogFieldsRequired      = "请填写有效的博客名称 / 站点 / Feed 地址"              // E-08-02
	msgBlogNameTooLong         = "博客名称最多 100 字"                           // E-08-02
	msgBlogIntroTooLong        = "博客简介最多 500 字"                           // E-08-02
	msgFeedUnparsablePrefix    = "Feed 无法解析："                             // E-08-02，后接自动检查原因
	msgEnabledRequired         = "请提供 enabled 开关值"                        // E-08-02
	msgApproveArticlesRequired = "请选择要通过的文章"                              // E-08-02
	msgFeedIncluded            = "该 Feed 已收录"                             // E-08-03
	msgArticleTagReadOnly      = "文章 tag 由 feed 生成，不可写入；博客标签请用 blog_tags" // E-08-04 / E-06-01

	// E-11xx 通知与 outbox（F-11）
	msgNoNotificationAccess = "无权操作该通知" // E-11-04

	// E-13xx 关注（F-13）
	msgFollowLimitReached = "关注数量已达上限，请先取消部分关注" // E-13-01
	msgFollowBlogOffline  = "该博客已下架，无法关注"       // E-13-02

	// E-14xx 隐藏博客（F-14）
	msgBlockLimitReached    = "已达到隐藏数量上限，请先取消部分隐藏" // E-14-01
	msgBlockBlogUnavailable = "该博客暂不可隐藏"           // E-14-02

	// E-15xx 问题反馈（F-15）
	msgFeedbackCategoryRequired = "请选择反馈类别"                 // E-15-01
	msgFeedbackContentInvalid   = "反馈内容需 10–2000 字，且不含控制字符" // E-15-02
	msgFeedbackContactInvalid   = "联系邮箱格式不正确（留空即为匿名反馈）"     // E-15-03
	msgFeedbackPageURLTooLong   = "页面地址过长（上限 500 字符）"       // E-15-04
	msgFeedbackUnavailable      = "反馈服务暂不可用，请直接邮件联系"        // E-15-05

	// E-16xx 邮件提交入驻（免注册第二种方式）
	msgEmailApplyContentEmpty   = "请填写申请内容"             // E-16-01
	msgEmailApplyContentTooLong = "申请内容过长，请精简后重试"       // E-16-02
	msgEmailApplyUnavailable  = "申请暂无法提交，请稍后再试"       // E-16-03

	// E-90xx 横切（X-03 §2）
	msgInternalError      = "服务内部错误，请稍后重试"             // E-90-02
	msgNotImplemented     = "端点尚未实现：契约见 X-01，本响应为骨架占位" // E-90-01
	msgRateLimited        = "请求过于频繁，请稍后再试"             // E-90-03
	msgBodyTooLarge       = "请求体过大"                    // E-90-03 的 413 分支
	msgAuthAttemptCapped  = "尝试次数过多，请稍后再试或重新申请验证码"     // E-90-03 严格档
	msgCodeApplyCapped    = "验证码申请过于频繁，请稍后再试"          // E-90-03 严格档 apply_capped
	msgSameOriginRejected = "请求来源校验失败，请从本站发起操作"        // E-90-04

	// 自动检查失败原因，接在 msgFeedUnparsablePrefix 之后展示（F-08 手动加源）
	msgFeedCheckUnavailable = "检查超时或服务不可用"
	msgFeedSiteUnreachable  = "站点不可达"
	msgFeedUnparsableReason = "Feed 无法解析"
	msgFeedNoArticles       = "Feed 中无有效文章"

	// 认领 / 入驻响应里的 instructions（非错误体，但同样是给用户看的成品文案）
	msgClaimInstructions      = "方式一：发布一篇标题含验证码的 RSS 文章；方式二：在首页 <head> 加入值为该验证码的 meta 标签"
	msgSubmissionInstructions = "方式一：发布一篇标题含验证码的 RSS 文章；方式二：在首页 <head> 加入值为该验证码的 meta 标签。放置完成后调用校验接口。"
)
