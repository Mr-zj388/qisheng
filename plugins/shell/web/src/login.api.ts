import { LoginResponseSchema } from "@qisheng/proto/auth/v1/login_pb";
import type { LoginTokenJson } from "@qisheng/proto/common/v1/login_token_pb";
import { request, writeControlToken } from "@qisheng/ui-sdk";

export async function exchangeLoginToken(token: string): Promise<void> {
  const body: LoginTokenJson = { token };
  const { controlToken } = await request("/login", LoginResponseSchema, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  if (!controlToken) throw new Error("登录响应缺少控制令牌");
  writeControlToken(controlToken);
}
