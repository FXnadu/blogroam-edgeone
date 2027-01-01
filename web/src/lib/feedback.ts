/**
 * 问题反馈端 API 封装（F-15 / X-01 / X-03）
 * ---------------------------------------------------------------------------
 * - 唯一出口是 `POST /api/v1/feedback`：匿名可提，不依赖邮箱令牌。
 * - 入参字段与后端 feedback.Input 一一对应；`user_agent` 不由前端上报，
 *   入口层只从请求头取（F-15 §4）。
 * - 错误体遵循 X-03：`{ error: { code, message, request_id } }`，这里复用
 *   api.ts 的 ApiError（携带 HTTP 状态），让页面能区分 429 限流 / 503 装配
 *   故障与其他 4xx。
 * - PUBLIC_USE_MOCK=1 时只伪造成功响应，不写入任何真实反馈；生产构建脚本
 *   明确拒绝 mock 模式，因此不会把假提交带上线。
 */

import { ApiError } from './api';

const USE_MOCK = import.meta.env.PUBLIC_USE_MOCK === '1';
const ENDPOINT = '/api/v1/feedback';

/** 与后端 feedback 包的类别枚举逐字一致；改值等于改对外契约。 */
export type FeedbackCategory = 'bug' | 'content' | 'account' | 'other';

export interface FeedbackInput {
  category: FeedbackCategory;
  content: string;
  /** 选填：填了就校验格式，站方回信时使用；留空即匿名反馈。 */
  contact?: string;
  /** 选填：出现问题的页面地址，正文之外的排障线索。 */
  page_url?: string;
}

export interface FeedbackResult {
  accepted: boolean;
  /** 反馈编号，同时是 outbox 的 ref_id；回信时带上它便于对上记录。 */
  feedback_id: string;
}

/** 提交一条反馈。失败时抛出 ApiError（status 可用于区分限流 / 暂不可用）。 */
export async function submitFeedback(input: FeedbackInput): Promise<FeedbackResult> {
  if (USE_MOCK) {
    await new Promise((resolve) => setTimeout(resolve, 350));
    return {
      accepted: true,
      feedback_id: `fb-mock-${Date.now().toString(36)}`,
    };
  }

  const res = await fetch(ENDPOINT, {
    method: 'POST',
    credentials: 'same-origin',
    headers: {
      Accept: 'application/json',
      'Content-Type': 'application/json',
    },
    body: JSON.stringify({
      category: input.category,
      content: input.content,
      contact: input.contact ?? '',
      page_url: input.page_url ?? '',
    }),
  });

  if (!res.ok) {
    let message = `提交失败（${res.status}）`;
    try {
      const body = (await res.json()) as { error?: { message?: string } };
      if (body.error?.message) message = body.error.message;
    } catch {
      // 非 JSON 错误体，保留默认文案
    }
    throw new ApiError(message, res.status);
  }

  return res.json() as Promise<FeedbackResult>;
}
