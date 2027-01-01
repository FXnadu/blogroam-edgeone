/**
 * 邮件提交博客入驻的 API 封装（免注册第二种提交方式）
 * ---------------------------------------------------------------------------
 * - 匿名写请求：不带令牌，后端用严格档限流 + 同源校验防灌水。
 * - 成功响应只有 application_id，没有令牌 / 归属验证码：邮箱只用于站方回信，
 *   博客归属由人工回信后引导的既有 challenge 机制决定。
 * - 错误体遵循 X-03：{ error: { code, message, request_id } }，
 *   统一解析并抛出携带状态与 code 的 EmailApplyError。
 */

/** 用户在页面大文本框里写的申请原文，后端原样入 outbox，不解析字段。 */
export interface EmailApplyForm {
  content: string;
}

export interface EmailApplyResult {
  accepted: boolean;
  application_id: string;
}

export class EmailApplyError extends Error {
  readonly status: number;
  readonly code?: string;

  constructor(status: number, message: string, code?: string) {
    super(message);
    this.name = 'EmailApplyError';
    this.status = status;
    this.code = code;
  }
}

/** 匿名提交入驻申请：成功即入 outbox，由 worker 发到站方邮箱。 */
export async function sendEmailApplication(
  body: EmailApplyForm
): Promise<EmailApplyResult> {
  const res = await fetch('/api/v1/email-apply', {
    method: 'POST',
    credentials: 'same-origin',
    headers: {
      Accept: 'application/json',
      'Content-Type': 'application/json',
    },
    body: JSON.stringify(body),
  });

  if (!res.ok) {
    let message = `发送失败（${res.status}）`;
    let code: string | undefined;
    try {
      const parsed = (await res.json()) as {
        error?: { code?: string; message?: string };
      };
      if (parsed?.error?.message) message = parsed.error.message;
      code = parsed?.error?.code;
    } catch {
      // 非 JSON 错误体，保留默认文案
    }
    throw new EmailApplyError(res.status, message, code);
  }

  return (await res.json()) as EmailApplyResult;
}
