import { expect, type Page, type Request } from "@playwright/test";
import { test } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

async function observeErrors(page: Page) {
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
  return errors;
}

test("读取失败时禁止写入，保存后直接显示服务端确认的端点与密钥状态", async ({
  page,
}) => {
  const errors = await observeErrors(page);
  const token = await issueLoginToken(page.request);
  let failRead = true;
  let reads = 0;
  let writes = 0;
  await page.route("**/api/exa/settings", (route) => {
    if (route.request().method() === "PUT") {
      writes++;
      return route.continue();
    }
    reads++;
    // 首次读取无法解析，重新进入时响应缺少生效端点。
    if (reads === 1) return route.fulfill({ body: "{" });
    return failRead
      ? route.fulfill({ json: { code: 200, message: "OK", data: {} } })
      : route.continue();
  });
  await page.goto(`/settings#login=${token}`);
  const section = page.getByRole("region", { name: "网页搜索（Exa）" });
  const save = section.getByRole("button", { name: "保存网页搜索设置" });
  const retry = section.getByRole("button", { name: /重\s*试/ });
  await expect(section.getByRole("alert")).toContainText(
    "无法读取网页搜索设置",
  );
  await expect(save).toHaveCount(0);
  expect(writes).toBe(0);
  failRead = false;
  await retry.click();
  const endpoint = section.getByLabel("MCP 端点", { exact: true });
  await expect(endpoint).toHaveValue("https://mcp.exa.ai/mcp");
  failRead = true;
  await endpoint.fill("https://custom.example/mcp");
  await section.getByLabel("Exa API Key", { exact: true }).fill("test-secret");
  await save.click();
  await expect(section.getByRole("status")).toHaveText("已保存并生效");
  await expect(endpoint).toHaveValue("https://custom.example/mcp");
  await expect(section.getByText("已配置密钥")).toBeVisible();
  expect(reads).toBe(2);
  await page.getByRole("link", { name: "会话", exact: true }).click();
  await expect(section).toBeHidden();
  await page.getByRole("link", { name: "设置", exact: true }).click();
  await expect(retry).toBeVisible();
  await expect(save).toHaveCount(0);
  expect(writes).toBe(1);
  failRead = false;
  await retry.click();
  await expect(endpoint).toHaveValue("https://custom.example/mcp");
  await section.getByRole("checkbox", { name: "清空已保存的密钥" }).check();
  await endpoint.clear();
  await save.click();
  await expect(endpoint).toHaveValue("https://mcp.exa.ai/mcp");
  await expect(section.getByText("未配置密钥")).toBeVisible();
  expect(errors).toEqual([]);
});

test("网页搜索可更换、清空密钥并恢复默认端点，保存后不回显密钥", async ({
  page,
}) => {
  const errors = await observeErrors(page);
  const path = "/api/exa/settings";
  const official = "https://mcp.exa.ai/mcp";
  const custom = "https://search.example/mcp";
  const token = await issueLoginToken(page.request);
  await page.goto(`/settings#login=${token}`);
  const section = page.getByRole("region", { name: "网页搜索（Exa）" });
  const key = section.getByLabel("Exa API Key", { exact: true });
  const endpoint = section.getByLabel("MCP 端点", { exact: true });
  const save = section.getByRole("button", { name: "保存网页搜索设置" });
  const clear = section.getByRole("checkbox", { name: "清空已保存的密钥" });
  const saved = section.getByRole("status");
  await expect(section.getByText("未配置密钥")).toBeVisible();
  await expect(key).toHaveAttribute("type", "password");
  await expect(endpoint).toHaveValue(official);

  async function submit(data: { apiKey?: string; endpoint?: string }) {
    const response = page.waitForResponse(
      (r) => r.url().endsWith(path) && r.request().method() === "PUT",
    );
    await save.click();
    const result = await response;
    expect(result.status()).toBe(200);
    expect(result.request().postDataJSON()).toEqual(data);
    expect(await result.text()).not.toContain("test-secret");
    await expect(saved).toHaveText("已保存并生效");
    await expect(key).toHaveValue("");
    await expect(section).not.toContainText("test-secret");
    expect(await (await page.request.get(path)).text()).not.toContain(
      "test-secret",
    );
  }

  await key.fill("test-secret-1");
  await submit({ apiKey: "test-secret-1" });
  await page.reload();
  await expect(section.getByText("已配置密钥")).toBeVisible();
  await expect(key).toHaveValue("");

  await key.fill("test-secret-2");
  let invalidWrites = 0;
  const countWrites = (request: Request) => {
    if (request.url().endsWith(path) && request.method() === "PUT")
      invalidWrites++;
  };
  page.on("request", countWrites);
  for (const port of ["0", "65536", "", "+1"]) {
    await endpoint.fill(`https://search.example:${port}/mcp`);
    await save.click();
    await expect(
      section.getByText("端口必须是 1 到 65535 的十进制整数"),
    ).toBeVisible();
  }
  for (const host of [
    "127.1",
    "127.00.0.1",
    "127.256.0.1",
    "0x7f000001",
    "[::ffff:127.0.0.1]",
    "127.0.0.1.example",
    "localhost.example",
  ]) {
    await endpoint.fill(`http://${host}/mcp`);
    await save.click();
    await expect(
      section.getByText("非回环地址的 Exa 端点必须使用 HTTPS"),
    ).toBeVisible();
  }
  await expect(saved).toBeHidden();
  page.off("request", countWrites);
  expect(invalidWrites).toBe(0);
  await endpoint.fill(custom);
  await submit({ apiKey: "test-secret-2", endpoint: custom });
  await page.reload();
  await expect(endpoint).toHaveValue(custom);
  await expect(key).toHaveValue("");

  await endpoint.clear();
  await submit({ endpoint: "" });
  await expect(endpoint).toHaveValue(official);
  await clear.check();
  await submit({ apiKey: "" });
  await page.reload();
  await expect(section.getByText("未配置密钥")).toBeVisible();
  await expect(endpoint).toHaveValue(official);
  await expect(clear).toBeHidden();
  expect(errors).toEqual([]);
});
