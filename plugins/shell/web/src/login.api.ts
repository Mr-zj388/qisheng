import type { LoginTokenJson } from "@qisheng/proto/common/v1/login_token_pb";
import { request } from "@qisheng/ui-sdk";

export function exchangeLoginToken(token: string): Promise<void> {
  const body: LoginTokenJson = { token };
  return request("/login", null, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}
