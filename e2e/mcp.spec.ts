import { expect } from "@playwright/test";
import { readFile, readdir } from "node:fs/promises";
import { join } from "node:path";
import { test } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";
import type { ListServersResponseJson } from "../gen/ts/proto/mcp/v1/mcp_pb";

const path = "/api/mcp/servers";

// 用 Node 的标准输入输出提供本地测试服务，要求环境变量中存在已保存的密钥。
const script =
  `require("node:readline").createInterface({input:process.stdin}).on("line",line=>{
 const {method,id}=JSON.parse(line);
 if(id==null)return;
 const response={jsonrpc:"2.0",id};
 if(method==="initialize")response.result={protocolVersion:"2025-11-25",capabilities:{tools:{}},serverInfo:{name:"local",version:"1"}};
 else if(method==="tools/list" && process.env.API_TOKEN) response.result={tools:[{name:"inspect",inputSchema:{type:"object"},annotations:{readOnlyHint:true}},{name:"execute",inputSchema:{type:"object"}}]};
 else response.error={code:-32601,message:"method not found"};
 console.log(JSON.stringify(response))
})`.replaceAll("\n", " ");

test("MCP 服务增删改、连接与重连不回显凭据，所有写入要求登录会话和控制令牌", async ({
  page,
  instance,
}) => {
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  page.on("console", (m) => {
    if (m.type() === "error") errors.push(m.text());
  });
  await page.addInitScript(() =>
    document.addEventListener("securitypolicyviolation", (e) =>
      console.error(e.violatedDirective),
    ),
  );
  expect((await page.request.post(path, { data: {} })).status()).toBe(401);
  await page.goto("/settings#login=" + (await issueLoginToken(page.request)));
  const section = page.getByRole("region", { name: "MCP 服务" });
  const add = section.getByRole("button", { name: "添加 MCP 服务" });
  await expect(add).toBeVisible();
  for (const [method, suffix] of [
    ["POST", ""],
    ["PUT", "/unknown"],
    ["DELETE", "/unknown"],
    ["POST", "/unknown/reconnect"],
  ] as const) {
    expect((await page.request.fetch(path + suffix, { method })).status()).toBe(
      403,
    );
  }
  await add.click();
  const editor = page.getByRole("dialog");
  await editor.getByLabel("服务名称").fill("本机示例");
  await editor.getByText("本机 stdio").click();
  await editor.getByLabel("启动命令").fill(process.execPath);
  await editor.getByLabel("启动参数").fill("-e\n" + script);
  await editor.getByRole("button", { name: "添加敏感环境变量" }).click();
  await editor.getByLabel("敏感环境变量名").fill("API_TOKEN");
  await editor.getByLabel("敏感环境变量值").fill("mcp-test-secret");
  await editor.getByRole("button", { name: "保存服务" }).click();
  await expect(section.getByText("已连接", { exact: true })).toBeVisible({
    timeout: 10000,
  });
  for (const label of ["inspect", "只读", "execute", "危险"])
    await expect(section.getByText(label, { exact: true })).toBeVisible();
  await section.getByRole("button", { name: /^停\s*用$/ }).click();
  await expect(section.getByText("已停用", { exact: true })).toBeVisible();
  await section.getByRole("button", { name: /^编\s*辑$/ }).click();
  await expect(editor.getByLabel("服务名称")).toHaveValue("本机示例");
  await expect(editor.locator('input[value="mcp-test-secret"]')).toHaveCount(0);
  await editor.getByLabel("服务名称").fill("远程示例");
  await editor.getByText("远程 Streamable HTTP").click();
  await editor.getByText("替换凭据").click();
  await editor
    .getByLabel("服务地址")
    .fill("http://127.0.0.1:1/mcp?key=mcp-test-secret");
  await editor.getByLabel("Bearer 令牌").fill("mcp-test-secret");
  await editor.getByRole("button", { name: "保存服务" }).click();
  await expect(section.getByText("远程示例")).toBeVisible();
  await section.getByRole("button", { name: /^启\s*用$/ }).click();
  await expect(section.getByText("连接失败", { exact: true })).toBeVisible({
    timeout: 10000,
  });
  const retry = page.waitForResponse((r) => r.url().endsWith("/reconnect"));
  await section.getByRole("button", { name: /^重\s*连$/ }).click();
  expect((await retry).status()).toBe(200);
  await page.reload();
  await section.getByRole("button", { name: /^编\s*辑$/ }).click();
  await expect(editor.getByLabel("服务地址")).toHaveValue(
    "http://127.0.0.1:1/mcp",
  );
  await editor.getByRole("button", { name: /^取\s*消$/ }).click();
  const raw = await (await page.request.get(path)).text();
  expect(raw).not.toContain("mcp-test-secret");
  const result: { data: ListServersResponseJson } = JSON.parse(raw);
  expect(result.data.items?.[0]?.hasCredentials).toBe(true);
  expect(instance.stderr()).not.toContain("mcp-test-secret");
  const dir = join(instance.dataDir, "plugins", "mcp");
  for (const file of await readdir(dir)) {
    if (file.startsWith("mcp.db"))
      expect(
        (await readFile(join(dir, file))).includes("mcp-test-secret"),
      ).toBe(false);
  }
  await section.getByRole("button", { name: /^删\s*除$/ }).click();
  await page
    .getByRole("tooltip", { name: /删除「远程示例」及其凭据/ })
    .getByRole("button", { name: "删除服务" })
    .click();
  await expect(section.getByText("远程示例")).toHaveCount(0);
  expect(errors).toEqual([]);
});
