import { expect, type APIRequestContext } from "@playwright/test";
import type { IssueLoginTokenResponseJson } from "../gen/ts/proto/auth/v1/login_pb";

export async function issueLoginToken(request: APIRequestContext, origin = "") {
  const response = await request.post(origin + "/api/server/e2e-login-token");
  expect(response.status()).toBe(200);
  const body: { data: IssueLoginTokenResponseJson } = await response.json();
  if (!body.data.token) throw new Error("没有收到测试登录令牌");
  return body.data.token;
}
