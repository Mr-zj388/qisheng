import { spawn } from "node:child_process";
import { writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { expect } from "@playwright/test";
import { test } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

test("从 Google Gemini 预设登记服务并生成回答", async ({ page, instance }) => {
  const script = join(instance.dataDir, "gemini-model.json");
  await writeFile(
    script,
    JSON.stringify({
      models: ["gemini-4-hydrogen"],
      responses: [
        {
          chunks: [{ reasoning: "核对问题" }, { text: "Gemini 预设回答" }],
          finishReason: "stop",
        },
      ],
    }),
    "utf8",
  );
  const fake = spawn(resolve("bin/fakemodel-e2e.exe"), ["--script", script], {
    windowsHide: true,
    stdio: ["ignore", "pipe", "inherit"],
  });
  const closed = new Promise<void>((done) => fake.once("close", () => done()));
  let address = "";
  fake.stdout.setEncoding("utf8").on("data", (chunk: string) => {
    address += chunk;
  });
  fake.on("error", (error) => {
    address = error.message;
  });
  try {
    await expect
      .poll(() => address.trim(), { message: "等待 Gemini 假模型公布端口" })
      .toMatch(/^127\.0\.0\.1:\d+$/);
    const token = await issueLoginToken(page.request);
    await page.goto(`/settings#login=${token}`);
    const settings = page.getByRole("region", { name: "模型服务" });
    await settings.getByRole("button", { name: "添加模型服务" }).click();
    const editor = page.getByRole("dialog", { name: "添加模型服务" });
    await editor.getByRole("combobox", { name: "厂商预设" }).click();
    await page.getByText("Google Gemini", { exact: true }).click();
    await expect(editor.getByLabel("服务地址")).toHaveValue(
      "https://generativelanguage.googleapis.com/v1beta",
    );
    await expect(editor.getByText("Gemini", { exact: true })).toBeVisible();
    await editor.getByLabel("服务地址").fill(`http://${address.trim()}/v1beta`);
    await editor.getByLabel("API Key", { exact: true }).fill("gemini-test-key");
    await editor.getByRole("button", { name: "保存服务" }).click();
    const provider = settings.getByLabel("Google Gemini", { exact: true });
    await expect(provider.getByText("Gemini", { exact: true })).toBeVisible();
    const chooseDefault = provider.getByRole("button", { name: "设为默认" });
    if (await chooseDefault.isEnabled()) await chooseDefault.click();
    await expect(provider.getByText("默认模型", { exact: true })).toBeVisible();

    await page.goto("/conversations");
    await page.getByRole("button", { name: "新建会话" }).click();
    await page.getByRole("combobox", { name: "思考档位" }).click();
    await page.getByText("medium", { exact: true }).click();
    await page.getByRole("textbox", { name: "提问" }).fill("请验证 Gemini");
    await page.getByRole("button", { name: "发送" }).click();
    await expect(
      page.getByText("Gemini 预设回答", { exact: true }),
    ).toBeVisible();
  } finally {
    fake.kill();
    await closed;
  }
});
