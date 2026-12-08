import { fromJson } from "@bufbuild/protobuf";
import type { DescMessage, JsonValue, MessageShape } from "@bufbuild/protobuf";

const CONTROL_TOKEN_KEY = "qisheng.controlToken";
const CONTROL_TOKEN_HEADER = "X-Qisheng-Control-Token";
const CONTROL_TOKEN_ERROR = "CONTROL_TOKEN_REQUIRED";

export function readControlToken(): string | null {
  return globalThis.localStorage?.getItem(CONTROL_TOKEN_KEY) ?? null;
}

export function writeControlToken(token: string): void {
  globalThis.localStorage?.setItem(CONTROL_TOKEN_KEY, token);
}

export function clearControlToken(): void {
  globalThis.localStorage?.removeItem(CONTROL_TOKEN_KEY);
}

export interface RequestOptions extends RequestInit {
  /** 为同源受保护的写接口附加当前源中的控制令牌。 */
  requireControlToken?: boolean;
}

/** 统一 HTTP 错误，可用 errorCode 判断业务原因，用 traceId 排查请求。 */
export class ApiError extends Error {
  override readonly name = "ApiError";

  constructor(
    message: string,
    readonly errorCode: string,
    readonly status: number,
    readonly traceId?: string,
    options?: ErrorOptions,
  ) {
    super(message, options);
  }
}

/** 请求统一响应体。传入 null 表示接口成功时 data 必须为 null。 */
export function request(
  path: string,
  schema: null,
  init?: RequestOptions,
): Promise<void>;
export function request<Desc extends DescMessage>(
  path: string,
  schema: Desc,
  init?: RequestOptions,
): Promise<MessageShape<Desc>>;
export async function request<Desc extends DescMessage>(
  path: string,
  schema: Desc | null,
  init?: RequestOptions,
): Promise<MessageShape<Desc> | void> {
  const { requireControlToken, ...options } = init ?? {};
  let fetchOptions = init && options;
  if (requireControlToken) {
    const headers = new Headers(options.headers);
    const token = readControlToken();
    if (token) headers.set(CONTROL_TOKEN_HEADER, token);
    fetchOptions = { ...options, headers, mode: "same-origin" };
  }
  let response: Response;
  try {
    response = await fetch(path, fetchOptions);
  } catch (cause) {
    if (init?.signal?.aborted) throw cause;
    throw new ApiError("无法连接到服务", "NETWORK_ERROR", 0, undefined, {
      cause,
    });
  }

  let body: JsonValue;
  try {
    body = await response.json();
  } catch (cause) {
    if (init?.signal?.aborted) throw cause;
    throw new ApiError(
      "服务返回了无法读取的响应",
      "INVALID_RESPONSE",
      response.status,
      undefined,
      { cause },
    );
  }
  if (
    typeof body !== "object" ||
    body === null ||
    Array.isArray(body) ||
    body.code !== response.status ||
    typeof body.message !== "string" ||
    body.data === undefined
  ) {
    throw new ApiError(
      "服务响应格式不正确",
      "INVALID_RESPONSE",
      response.status,
    );
  }

  if (!response.ok) {
    const errorCode =
      typeof body.errorCode === "string" ? body.errorCode : "HTTP_ERROR";
    const controlRejected =
      requireControlToken &&
      response.status === 403 &&
      errorCode === CONTROL_TOKEN_ERROR;
    // 兑换一次性登录令牌失败时，当前的登录会话仍可能有效。
    if (
      controlRejected ||
      (response.status === 401 &&
        errorCode === "UNAUTHORIZED" &&
        path !== "/login")
    ) {
      clearControlToken();
    }
    throw new ApiError(
      controlRejected
        ? "控制令牌缺失或无效。请重新运行 qisheng open 或重启桌面窗口。"
        : body.message,
      errorCode,
      response.status,
      typeof body.traceId === "string" ? body.traceId : undefined,
    );
  }

  if (schema === null) {
    if (body.data === null) return;
    throw new ApiError(
      "服务返回了预期之外的数据",
      "INVALID_RESPONSE",
      response.status,
    );
  }

  try {
    return fromJson(schema, body.data);
  } catch (cause) {
    throw new ApiError(
      "服务返回的数据不符合接口契约",
      "INVALID_RESPONSE",
      response.status,
      undefined,
      { cause },
    );
  }
}
