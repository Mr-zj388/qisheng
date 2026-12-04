import { spawn } from "node:child_process";
import { writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { expect } from "@playwright/test";
import { test } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

test("首页进入会话页，新建会话后逐块显示回答，并提示 API Key 错误", async ({
  page,
  instance,
}) => {
  const script = join(instance.dataDir, "conversation-model.json");
  await writeFile(
    script,
    JSON.stringify({
      models: ["browser-model"],
      responses: [
        {
          chunks: [{ text: "第一块文字" }, { text: "，第二块文字" }],
          delayMs: 1800,
          finishReason: "stop",
        },
        { fault: { kind: "http", status: 401 } },
      ],
    }),
    "utf8",
  );
  const process = spawn(
    resolve("bin/fakemodel-e2e.exe"),
    ["--script", script],
    {
      windowsHide: true,
      stdio: ["ignore", "pipe", "pipe"],
    },
  );
  const exited = new Promise<void>((done) =>
    process.once("close", () => done()),
  );
  let address = "";
  let diagnostics = "";
  process.stdout
    .setEncoding("utf8")
    .on("data", (chunk: string) => (address += chunk));
  process.stderr
    .setEncoding("utf8")
    .on("data", (chunk: string) => (diagnostics += chunk));
  process.on("error", (error) => (diagnostics += error.message));
  try {
    await expect
      .poll(() => address.trim(), { message: "等待假模型服务公布端口" })
      .toMatch(/^127\.0\.0\.1:\d+$/);
    const token = await issueLoginToken(page.request);
    expect(
      (await page.request.post("/login", { data: { token } })).status(),
    ).toBe(200);

    await page.goto("/");
    await expect(page).toHaveURL(/\/conversations$/);
    await expect(
      page.getByRole("heading", { name: "会话", exact: true }),
    ).toBeVisible();
    await expect
      .poll(async () => {
        const response = await page.request.get("/api/models/providers");
        return response.status();
      })
      .toBe(405);
    const registration = await page.request.post("/api/models/providers", {
      data: {
        name: "浏览器假模型",
        modelId: "browser-model",
        apiKey: "browser-fake-key",
        protocol: "MODEL_PROTOCOL_CHAT_COMPLETIONS",
        baseUrl: "http://" + address.trim(),
      },
    });
    expect(registration.status()).toBe(201);
    expect(await registration.text()).not.toContain("browser-fake-key");

    await page.getByRole("button", { name: "新建会话" }).click();
    await expect(page).toHaveURL(/\/conversations\/[\da-f-]+$/);
    await expect(
      page.getByRole("navigation", { name: "会话列表" }).getByRole("link"),
    ).toHaveCount(1);
    const input = page.getByRole("textbox", { name: "提问" });
    const send = page.getByRole("button", { name: "发送" });
    await input.fill("请分两块回答");
    await send.click();
    const answer = page.getByLabel("回答内容");
    await expect(answer).toHaveText("第一块文字");
    await expect(answer).toHaveText("第一块文字，第二块文字");
    await expect(page.getByText("正在生成回答…")).toBeHidden();

    await input.fill("检查 API Key");
    await send.click();
    await expect(page.getByRole("alert")).toContainText(
      "模型服务拒绝了 API Key",
    );
    await expect(page.getByRole("alert")).toContainText("请检查模型服务的配置");
  } finally {
    process.kill();
    await exited;
    if (diagnostics) {
      await test.info().attach("假模型服务诊断", {
        body: diagnostics,
        contentType: "text/plain",
      });
    }
  }
});
