import { expect } from "@playwright/test";
import type { ListToolsResponseJson } from "../gen/ts/proto/tools/v1/tools_pb";
import { test } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

const settings = "/api/tools/settings";
const rules = "/api/tools/approval-rules";

test("工具分级与默认审批模式在刷新后保留，写入需要控制令牌", async ({
  page,
}) => {
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("console", (message) => {
    if (message.type() === "error") errors.push(message.text());
  });
  await page.addInitScript(() => {
    document.addEventListener("securitypolicyviolation", (event) =>
      console.error(event.violatedDirective),
    );
  });
  expect(
    (
      await page.request.put(settings, {
        data: { mode: "APPROVAL_MODE_REQUEST" },
      })
    ).status(),
  ).toBe(401);
  const token = await issueLoginToken(page.request);
  await page.goto("/settings#login=" + token);
  const section = page.getByRole("region", { name: "工具与审批" });
  await expect(
    section.getByText("current_time", { exact: true }),
  ).toBeVisible();
  await expect(section.getByText("web_search", { exact: true })).toBeVisible();
  await expect(section.getByText("web_fetch", { exact: true })).toBeVisible();
  await expect(section.getByText("只读", { exact: true })).toHaveCount(3);
  expect(
    (await page.request.put("/api/exa/settings", { data: {} })).status(),
  ).toBe(403);
  await expect(section.getByRole("radio", { name: "请求批准" })).toBeChecked();
  expect(
    (
      await page.request.put(settings, {
        data: { mode: "APPROVAL_MODE_FULL_ACCESS" },
      })
    ).status(),
  ).toBe(403);
  expect((await page.request.delete(rules + "/unknown")).status()).toBe(403);
  const save = page.waitForResponse(
    (r) => r.url().endsWith(settings) && r.request().method() === "PUT",
  );
  await section.getByText("完全访问", { exact: true }).click();
  expect((await save).status()).toBe(200);
  await page.reload();
  await expect(section.getByRole("radio", { name: "完全访问" })).toBeChecked();
  await expect(
    section.getByText(/危险工具.*交互会话.*无人值守自动化.*直接放行未知网址/),
  ).toBeVisible();
  const reset = page.waitForResponse(
    (r) => r.url().endsWith(settings) && r.request().method() === "PUT",
  );
  await section.getByText("请求批准", { exact: true }).click();
  expect((await reset).status()).toBe(200);
  expect(errors).toEqual([]);
});

test("跳过无效外部工具后仍能查看可用工具、切换模式和撤销规则", async ({
  page,
}) => {
  // tools 已过滤无效条目，设置分区收到其余工具的正常目录。
  await page.route("**/api/tools", async (route) => {
    const response = await route.fetch();
    const body: { data: ListToolsResponseJson } = await response.json();
    body.data.tools?.push({
      name: "mcp__my_server__good",
      riskLevel: "TOOL_RISK_LEVEL_READ_ONLY",
    });
    await route.fulfill({ response, json: body });
  });
  let revoked = false;
  await page.route("**" + rules, (route) =>
    route.fulfill({
      json: {
        code: 200,
        message: "OK",
        data: {
          rules: revoked
            ? []
            : [
                {
                  id: "demo",
                  scope: "APPROVAL_RULE_SCOPE_DOMAIN",
                  target: "example.test",
                },
              ],
        },
      },
    }),
  );
  await page.route("**" + rules + "/demo", (route) => {
    expect(route.request().method()).toBe("DELETE");
    expect(route.request().headers()["x-qisheng-control-token"]).toBeTruthy();
    revoked = true;
    return route.fulfill({ json: { code: 200, message: "OK", data: null } });
  });
  const token = await issueLoginToken(page.request);
  await page.goto("/settings#login=" + token);
  const section = page.getByRole("region", { name: "工具与审批" });
  await expect(
    section.getByText("current_time", { exact: true }),
  ).toBeVisible();
  await expect(
    section.getByText("mcp__my_server__good", { exact: true }),
  ).toBeVisible();
  const save = page.waitForResponse(
    (r) => r.url().endsWith(settings) && r.request().method() === "PUT",
  );
  await section.getByText("帮我批准", { exact: true }).click();
  expect((await save).status()).toBe(200);
  await expect(section.getByRole("radio", { name: "帮我批准" })).toBeChecked();
  await expect(section.getByText("example.test")).toBeVisible();
  await section.getByRole("button", { name: "撤销 example.test" }).click();
  await expect(section.getByText("暂无放行规则")).toBeVisible();
  expect(revoked).toBe(true);
});
