import { fromJson } from "@bufbuild/protobuf";
import type { DescMessage, JsonValue, MessageShape } from "@bufbuild/protobuf";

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
  init?: RequestInit,
): Promise<void>;
export function request<Desc extends DescMessage>(
  path: string,
  schema: Desc,
  init?: RequestInit,
): Promise<MessageShape<Desc>>;
export async function request<Desc extends DescMessage>(
  path: string,
  schema: Desc | null,
  init?: RequestInit,
): Promise<MessageShape<Desc> | void> {
  let response: Response;
  try {
    response = await fetch(path, init);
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
    throw new ApiError(
      body.message,
      typeof body.errorCode === "string" ? body.errorCode : "HTTP_ERROR",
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
