import { once } from "node:events";
import { createServer } from "node:http";
import { expect } from "@playwright/test";
import { test } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

test("选择 OpenAI 预设会保存并显示 Responses 协议", async ({ page }) => {
  const token = await issueLoginToken(page.request);
  await page.goto(`/settings#login=${token}`);
  const settings = page.getByRole("region", { name: "模型服务" });
  await settings.getByRole("button", { name: "添加模型服务" }).click();
  const editor = page.getByRole("dialog", { name: "添加模型服务" });
  await editor.getByRole("combobox", { name: "厂商预设" }).click();
  await page.getByText("OpenAI", { exact: true }).click();
  await expect(
    editor.getByText("OpenAI Responses", { exact: true }),
  ).toBeVisible();
  await editor.getByRole("button", { name: "保存服务" }).click();
  const saved = settings.getByLabel("OpenAI", { exact: true });
  await expect(
    saved.getByText("OpenAI Responses", { exact: true }),
  ).toBeVisible();
  await saved.getByRole("button", { name: "编辑服务" }).click();
  await expect(
    page
      .getByRole("dialog", { name: "编辑模型服务" })
      .getByText("OpenAI Responses", { exact: true }),
  ).toBeVisible();
});

test("从 DeepSeek 预设添加服务并按保存后的能力显示思考档位", async ({
  page,
}) => {
  const token = await issueLoginToken(page.request);
  await page.goto(`/settings#login=${token}`);
  const settings = page.getByRole("region", { name: "模型服务" });
  await settings.getByRole("button", { name: "添加模型服务" }).click();
  const editor = page.getByRole("dialog", { name: "添加模型服务" });
  await editor.getByRole("combobox", { name: "厂商预设" }).click();
  await page.getByText("DeepSeek", { exact: true }).click();
  await expect(editor.getByLabel("服务地址")).toHaveValue(
    "https://api.deepseek.com",
  );
  await expect(
    editor.getByText("Chat Completions", { exact: true }),
  ).toBeVisible();
  await expect(
    editor.getByText("DeepSeek Flash、DeepSeek V4 Pro", { exact: true }),
  ).toBeVisible();
  await editor
    .getByLabel("API Key", { exact: true })
    .fill("playwright-model-setting-key");
  await editor.getByRole("button", { name: "保存服务" }).click();

  const provider = settings.getByLabel("DeepSeek", { exact: true });
  await expect(provider.getByText("API Key 已设置")).toBeVisible();
  await provider.getByRole("button", { name: "编辑服务" }).click();
  const editService = page.getByRole("dialog", { name: "编辑模型服务" });
  await expect(editService.getByLabel("API Key", { exact: true })).toHaveValue(
    "",
  );
  await editService.getByText("高级设置", { exact: true }).click();
  const retriesBeforeOutput = editService.getByLabel("输出前最多重试次数");
  const retriesAfterOutput = editService.getByLabel("输出后最多重试次数");
  await expect(retriesBeforeOutput).toHaveValue("");
  await expect(retriesAfterOutput).toHaveValue("");
  await retriesBeforeOutput.fill("0");
  await retriesAfterOutput.fill("3");
  await editService.getByRole("button", { name: "保存服务" }).click();
  await expect(editService).toBeHidden();
  await provider.getByRole("button", { name: "编辑服务" }).click();
  await editService.getByText("高级设置", { exact: true }).click();
  await expect(retriesBeforeOutput).toHaveValue("0");
  await expect(retriesAfterOutput).toHaveValue("3");
  await editService.getByRole("button", { name: "取消" }).click();
  const flash = provider.getByLabel("DeepSeek Flash", { exact: true });
  const chooseDefault = flash.getByRole("button", { name: "设为默认" });
  if (await chooseDefault.isEnabled()) await chooseDefault.click();
  await expect(flash.getByText("默认模型", { exact: true })).toBeVisible();

  const conversation = await page.context().newPage();
  await conversation.goto(new URL("/conversations", page.url()).href);
  await conversation.getByRole("button", { name: "新建会话" }).click();
  const conversationThinking = conversation.getByRole("combobox", {
    name: "思考档位",
  });
  await conversationThinking.click();
  await conversation.getByText("high", { exact: true }).click();
  const draft = "旧档位的提问";
  const question = conversation.getByRole("textbox", { name: "提问" });
  await question.fill(draft);
  await page.bringToFront();
  await flash.getByRole("button", { name: "编辑能力" }).click();
  const editModel = page.getByRole("dialog", { name: "编辑模型能力" });
  await expect(editModel.getByLabel("上下文窗口（token）")).toHaveValue(
    "1048576",
  );
  await expect(
    editModel.getByRole("checkbox", { name: "支持图片输入" }),
  ).toBeChecked();
  const thinking = editModel.getByRole("combobox", { name: "思考档位" });
  const levels = ["low", "high", "max"];
  for (const level of levels) {
    await expect(editModel.getByText(level, { exact: true })).toBeVisible();
  }
  for (let count = 0; count < levels.length; count++) {
    await thinking.press("Backspace");
  }
  await editModel.getByRole("button", { name: "保存模型" }).click();
  await expect(editModel).toBeHidden();
  await expect(conversationThinking).toBeVisible();
  const rejected = conversation.waitForResponse((response) =>
    response.url().endsWith("/ask"),
  );
  // 提交后台页的原表单，避免点击先触发窗口聚焦。
  await question.evaluate((input) => input.closest("form")?.requestSubmit());
  expect((await rejected).status()).toBe(422);
  await expect(conversation.getByRole("alert")).toContainText(
    "当前模型不支持所选思考档位",
  );
  await expect(conversationThinking).toBeHidden();
  await expect(question).toHaveValue(draft);
  await expect(conversation.getByLabel("提问内容")).toHaveCount(0);

  await flash.getByRole("button", { name: "编辑能力" }).click();
  const reopenedThinking = editModel.getByRole("combobox", {
    name: "思考档位",
  });
  await reopenedThinking.fill("high");
  await reopenedThinking.press("Enter");
  await reopenedThinking.press("Escape");
  await editModel.getByRole("button", { name: "保存模型" }).click();
  await expect(editModel).toBeHidden();
  await conversation.bringToFront();
  await conversation.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(conversationThinking).toBeVisible();
});

test("手动配置后勾选远端模型、核对能力并设为默认", async ({ page }) => {
  const server = createServer((req, res) => {
    if (req.url !== "/models") {
      res.writeHead(404).end();
      return;
    }
    res.setHeader("Content-Type", "application/json");
    res.end(
      JSON.stringify({
        data: [
          { id: "local/another-model" },
          { id: "local/remote-model" },
          { id: ".." },
        ],
      }),
    );
  });
  server.listen(0, "127.0.0.1");
  try {
    await once(server, "listening");
    const address = server.address();
    if (!address || typeof address === "string")
      throw new Error("测试模型端口未监听");
    const token = await issueLoginToken(page.request);
    await page.goto(`/settings#login=${token}`);
    const settings = page.getByRole("region", { name: "模型服务" });
    await settings.getByRole("button", { name: "添加模型服务" }).click();
    const editor = page.getByRole("dialog", { name: "添加模型服务" });
    await editor.getByLabel("服务名称").fill("本地模型服务");
    await editor
      .getByLabel("服务地址")
      .fill(`http://127.0.0.1:${address.port}`);
    await editor
      .getByLabel("API Key", { exact: true })
      .fill("browser-local-model-key");
    await editor.getByRole("button", { name: "保存服务" }).click();

    const provider = settings.getByLabel("本地模型服务", { exact: true });
    await provider.getByRole("button", { name: "测试连接" }).click();
    await expect(provider.getByText("连接成功")).toBeVisible();
    await provider.getByRole("button", { name: "拉取远端模型" }).click();
    const picker = page.getByRole("dialog", { name: "添加模型" });
    await picker
      .getByRole("checkbox", { name: "..（能力待确认）", exact: true })
      .check();
    await picker
      .getByRole("checkbox", { name: "local/another-model（能力待确认）" })
      .check();
    await picker
      .getByRole("checkbox", { name: "local/remote-model（能力待确认）" })
      .check();
    await picker.getByRole("button", { name: /^添加所选模型/ }).click();
    const dotModel = provider.getByLabel("..", { exact: true });
    await dotModel.getByRole("button", { name: "删除模型" }).click();
    await page.getByRole("button", { name: /^删\s*除$/ }).click();
    await expect(dotModel).toHaveCount(0);
    await expect(
      provider.getByText("API Key 已设置", { exact: true }),
    ).toBeVisible();
    await expect(
      provider.getByLabel("local/another-model", { exact: true }),
    ).toBeVisible();
    const model = provider.getByLabel("local/remote-model");
    await expect(model.getByText("能力待确认")).toBeVisible();
    await model.getByRole("button", { name: "编辑能力" }).click();
    const capabilities = page.getByRole("dialog", { name: "编辑模型能力" });
    await expect(
      capabilities.getByText("目录外模型，请核对能力"),
    ).toBeVisible();
    await expect(capabilities.getByLabel("上下文窗口（token）")).toHaveValue(
      "32768",
    );
    await expect(capabilities.getByLabel("输出上限（token）")).toHaveValue(
      "4096",
    );
    await expect(
      capabilities.getByRole("checkbox", { name: "支持图片输入" }),
    ).not.toBeChecked();
    await expect(
      capabilities.getByRole("checkbox", { name: "支持工具调用" }),
    ).not.toBeChecked();
    await capabilities
      .getByRole("checkbox", { name: "我已核对模型能力" })
      .check();
    await capabilities.getByRole("button", { name: "保存模型" }).click();
    await expect(model.getByText("能力待确认")).toBeHidden();
    await model.getByRole("button", { name: "设为默认" }).click();
    await expect(model.getByText("默认模型", { exact: true })).toBeVisible();

    const saveKey = async (key: string) => {
      await provider.getByRole("button", { name: "编辑服务" }).click();
      const service = page.getByRole("dialog", { name: "编辑模型服务" });
      await service.getByLabel("API Key", { exact: true }).fill(key);
      await service.getByRole("button", { name: "保存服务" }).click();
      await expect(service).toBeHidden();
    };
    await saveKey("browser-new-key");
    await expect(provider.getByText("连接成功")).toBeHidden();
    let markHeld: () => void = () => {};
    const held = new Promise<void>((resolve) => (markHeld = resolve));
    let release: () => void = () => {};
    const released = new Promise<void>((resolve) => (release = resolve));
    const probePattern = "**/api/models/providers/*/test-connection";
    await page.route(
      probePattern,
      async (route) => {
        const response = await route.fetch();
        markHeld();
        await released;
        await route.fulfill({ response });
      },
      { times: 1 },
    );
    const outdated = page.waitForResponse((response) =>
      response.url().endsWith("/test-connection"),
    );
    try {
      await provider.getByRole("button", { name: "测试连接" }).click();
      await held;
      await saveKey("browser-replaced-key");
    } finally {
      release();
    }
    expect((await outdated).ok()).toBe(true);
    await expect(provider.getByText("连接成功")).toBeHidden();
    await provider.getByRole("button", { name: "测试连接" }).click();
    await expect(provider.getByText("连接成功")).toBeVisible();

    await page.goto("/conversations");
    await page.getByRole("button", { name: "新建会话" }).click();
    await expect(
      page.getByText("local/remote-model", { exact: true }),
    ).toBeVisible();
    await expect(page.getByRole("combobox", { name: "思考档位" })).toBeHidden();
  } finally {
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    );
  }
});

test("选择 Anthropic Messages 预设并保存协议", async ({ page }) => {
  const token = await issueLoginToken(page.request);
  await page.goto(`/settings#login=${token}`);
  const settings = page.getByRole("region", { name: "模型服务" });
  await settings.getByRole("button", { name: "添加模型服务" }).click();
  const editor = page.getByRole("dialog", { name: "添加模型服务" });
  await editor.getByRole("combobox", { name: "厂商预设" }).click();
  await page.getByText("Anthropic（Messages）", { exact: true }).click();
  await expect(editor.getByLabel("服务地址")).toHaveValue(
    "https://api.anthropic.com",
  );
  await expect(
    editor.getByText("Anthropic Messages", { exact: true }),
  ).toBeVisible();
  await editor
    .getByLabel("API Key", { exact: true })
    .fill("playwright-anthropic-test-key");
  await editor.getByRole("button", { name: "保存服务" }).click();
  const provider = settings.getByLabel("Anthropic（Messages）", {
    exact: true,
  });
  await expect(
    provider.getByText("Anthropic Messages", { exact: true }),
  ).toBeVisible();
  await expect(provider.getByLabel("Claude Haiku 5.5")).toBeVisible();
  await provider.getByRole("button", { name: "编辑服务" }).click();
  const editService = page.getByRole("dialog", { name: "编辑模型服务" });
  await expect(
    editService.getByText("Anthropic Messages", { exact: true }),
  ).toBeVisible();
  await editService.getByRole("button", { name: "取消" }).click();
  await provider.getByRole("button", { name: "删除服务" }).click();
  await page.getByRole("button", { name: /^删\s*除$/ }).click();
  await expect(provider).toBeHidden();
});
