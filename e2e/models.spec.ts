import { once } from "node:events";
import { createServer } from "node:http";
import { expect } from "@playwright/test";
import { test } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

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
  await editService.getByRole("button", { name: "取消" }).click();
  const flash = provider.getByLabel("DeepSeek Flash", { exact: true });
  const chooseDefault = flash.getByRole("button", { name: "设为默认" });
  if (await chooseDefault.isEnabled()) await chooseDefault.click();
  await expect(flash.getByText("默认模型", { exact: true })).toBeVisible();

  await page.goto("/conversations");
  await page.getByRole("button", { name: "新建会话" }).click();
  await expect(page.getByRole("combobox", { name: "思考档位" })).toBeVisible();
  const conversation = page.url();

  await page.goto("/settings");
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
  await page.goto(conversation);
  await expect(page.getByText("DeepSeek Flash", { exact: true })).toBeVisible();
  await expect(page.getByRole("combobox", { name: "思考档位" })).toBeHidden();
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
        data: [{ id: "local/another-model" }, { id: "local/remote-model" }],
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
    await editor.getByRole("button", { name: "保存服务" }).click();

    const provider = settings.getByLabel("本地模型服务", { exact: true });
    await provider.getByRole("button", { name: "测试连接" }).click();
    await expect(provider.getByText("连接成功")).toBeVisible();
    await provider.getByRole("button", { name: "拉取远端模型" }).click();
    const picker = page.getByRole("dialog", { name: "添加模型" });
    await picker
      .getByRole("checkbox", { name: "local/another-model（能力待确认）" })
      .check();
    await picker
      .getByRole("checkbox", { name: "local/remote-model（能力待确认）" })
      .check();
    await picker.getByRole("button", { name: /^添加所选模型/ }).click();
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
