import { expect } from "@playwright/test";
import { test } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

test("网页搜索可更换、清空密钥并恢复默认端点，保存后不回显密钥", async ({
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
  for (const host of ["127.0.0.1.example", "localhost.example"]) {
    await endpoint.fill(`http://${host}/mcp`);
    await save.click();
    await expect(
      section.getByText("非回环地址的 Exa 端点必须使用 HTTPS"),
    ).toBeVisible();
  }
  await expect(saved).toBeHidden();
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
