import { readFile, readdir, rename } from "node:fs/promises";
import { createServer, request, type ServerResponse } from "node:http";
import { join } from "node:path";
import { expect, type Page } from "@playwright/test";
import { waitForPluginReady } from "./console.fixture";
import { test } from "./fakemodel.fixture";
import { issueLoginToken } from "./login.fixture";

const thoughtImage = '<img src="https://thinking.example.test/diagram.png">';
const finalThought = `，再确认\n\n\\${thoughtImage}`;

test.describe("会话续传与中断", () => {
  test.use({
    modelScript: {
      models: ["deepseek-flash"],
      responses: [
        {
          chunks: [
            { reasoning: "**分析问题**" },
            { reasoning: "，核对条件", beforeGate: "thinking-tail" },
            { reasoning: finalThought, beforeGate: "thinking-finish" },
            { text: "第一块文字", beforeGate: "answer-head" },
            { text: "，第二块文字", beforeGate: "browser-tail" },
            { text: "。", beforeGate: "browser-finish" },
          ],
          finishReason: "stop",
        },
        { fault: { kind: "http", status: 401 } },
        {
          chunks: [
            { text: "需要保留的半截回答" },
            { text: "不能出现在会话里的文字", beforeGate: "stop-tail" },
          ],
          finishReason: "stop",
        },
        {
          chunks: [{ text: "从原处续写的回答", beforeGate: "continue-first" }],
          finishReason: "stop",
        },
        {
          chunks: [
            { text: "断开实时连接前收到的内容" },
            { text: "停止后不应出现", beforeGate: "offline-stop-tail" },
          ],
          finishReason: "stop",
        },
        {
          chunks: [
            { text: "即将保存的回答" },
            { text: "。", beforeGate: "storage-tail" },
          ],
          finishReason: "stop",
        },
        { chunks: [{ text: "标题失败前的回答" }], finishReason: "stop" },
      ],
      titleResponses: [
        { chunks: [{ text: "分段回答" }] },
        { fault: { kind: "http", status: 401 } },
      ],
    },
  });

  test("多窗口续传、停止继续和会话保存故障", async ({
    page,
    instance,
    fakeModel,
  }) => {
    // 多窗口和多次刷新会反复加载会话页，降速下全流程会超过默认的 30 秒。
    test.setTimeout(60_000);
    await page.addInitScript(() => {
      window.EventSource = class extends EventSource {
        constructor(url: string | URL, options?: EventSourceInit) {
          super(url, options);
          if (
            /^\/api\/conversations\/[^/]+\/events$/.test(
              new URL(this.url).pathname,
            )
          ) {
            window.addEventListener(
              "test-disconnect-conversation",
              () => {
                this.close();
                this.dispatchEvent(new Event("error"));
              },
              { once: true },
            );
          }
        }
      };
    });
    const proxy = await conversationStreamProxy(instance.url);
    const thoughtRequests: string[] = [];
    const recordThoughtRequests = (request: { url(): string }) => {
      if (request.url().startsWith("https://thinking.example.test/"))
        thoughtRequests.push(request.url());
    };
    try {
      page.on("request", recordThoughtRequests);
      await loginToWorkspace(page);
      await fakeModel.register(page.request, "deepseek");

      const peer = await page.context().newPage();
      peer.on("request", recordThoughtRequests);
      const peerList = peer.getByRole("navigation", { name: "会话列表" });
      const subscribed = peer.waitForResponse(
        (response) =>
          new URL(response.url()).pathname === "/api/conversations/events" &&
          response.ok(),
      );
      await peer.goto(proxy.origin + "/conversations");
      await subscribed;
      await expect(peerList.getByRole("link")).toHaveCount(0);

      await page.getByRole("button", { name: "新建会话" }).click();
      await expect(page).toHaveURL(/\/conversations\/[\da-f-]+$/);
      await expect(
        page.getByRole("navigation", { name: "会话列表" }).getByRole("link"),
      ).toHaveCount(1);
      await expect(peerList.getByRole("link")).toHaveCount(1);
      await peerList.getByRole("link").click();
      const peerAnswer = peer.getByLabel("回答内容");
      await expect(peer).toHaveURL(proxy.origin + new URL(page.url()).pathname);
      const sameOriginPages =
        await test.step("同源三个详情页同时订阅时，列表和新建请求可完成", async () => {
          const detail = page.url();
          const detailEvents = "/api" + new URL(detail).pathname + "/events";
          const views = [];
          // 等每个窗口加载会话页后再计量详情订阅，两个订阅都保持打开。
          for (let index = 0; index < 2; index++) {
            const view = await page.context().newPage();
            await view.goto("/conversations");
            const session = view
              .getByRole("navigation", { name: "会话列表" })
              .getByRole("link");
            await expect(session).toBeVisible();
            const connected = view.waitForResponse(
              (response) =>
                new URL(response.url()).pathname === detailEvents &&
                response.ok(),
              { timeout: 5000 },
            );
            await session.click();
            await connected;
            views.push(view);
          }
          expect(
            await page.evaluate(async () => {
              const response = await fetch("/api/conversations", {
                signal: AbortSignal.timeout(5000),
              });
              return response.status;
            }),
          ).toBe(200);
          const third = views[1];
          const nextDetail = third.waitForResponse(
            (response) =>
              /^\/api\/conversations\/[^/]+\/events$/.test(
                new URL(response.url()).pathname,
              ) &&
              new URL(response.url()).pathname !==
                "/api" + new URL(detail).pathname + "/events" &&
              response.ok(),
            { timeout: 5000 },
          );
          await third.getByRole("button", { name: "新建会话" }).click();
          await expect(third).not.toHaveURL(detail, { timeout: 5000 });
          await nextDetail;
          await expect(peerList.getByRole("link")).toHaveCount(2, {
            timeout: 5000,
          });
          return views;
        });
      const input = page.getByRole("textbox", { name: "提问" });
      const send = page.getByRole("button", { name: "发送" });
      const levels = page.getByRole("combobox", { name: "思考档位" });
      await levels.click();
      await page.getByText("high", { exact: true }).click();
      await input.fill("请分三块回答");
      const asked = page.waitForResponse(
        (response) =>
          response.url().endsWith("/ask") && response.status() === 202,
        { timeout: 5000 },
      );
      await send.click();
      await asked;
      const answer = page.getByLabel("回答内容");
      const thoughts = page.getByLabel("思考内容");
      const peerThoughts = peer.getByLabel("思考内容");
      await expect(thoughts).toBeVisible();
      await expect(thoughts).toHaveText("分析问题");
      await expect(peerThoughts).toHaveText("分析问题");
      await expect(thoughts.locator("strong")).toHaveText("分析问题");
      await expect(answer).toHaveCount(0);

      await test.step("断线补发思考增量，刷新后从条目快照接续同一段思考", async () => {
        const resume = proxy.disconnectDetail();
        try {
          await expect(peer.getByRole("alert")).toContainText("已断开");
          await fakeModel.release("thinking-tail");
          await expect(thoughts).toHaveText("分析问题，核对条件");
          await expect(peerThoughts).toHaveText("分析问题");
        } finally {
          resume();
        }
        await expect(peerThoughts).toHaveText("分析问题，核对条件");
        expect(proxy.lastEventID()).toMatch(/^\d+\.\d+$/);

        await reloadConversation(peer);
        await expect(peer.getByText("正在思考", { exact: true })).toBeVisible();
        await expect(peerThoughts).toBeVisible();
        await expect(peerThoughts).toHaveText("分析问题，核对条件");
        await expect(peerThoughts.locator("strong")).toHaveText("分析问题");
        await expect(peerAnswer).toHaveCount(0);
        await fakeModel.release("thinking-finish");
        for (const content of [thoughts, peerThoughts]) {
          await expect(content.locator("p")).toHaveText([
            "分析问题，核对条件，再确认",
            thoughtImage,
          ]);
          await expect(content.locator("img, [src]")).toHaveCount(0);
        }
        expect(thoughtRequests).toEqual([]);
        await expect(peerThoughts).toHaveCount(1);
      });

      await fakeModel.release("answer-head");
      await expect(answer).toHaveText("第一块文字");
      await expect(peerAnswer).toHaveText("第一块文字");
      await expect(thoughts).toBeHidden();
      await expect(peerThoughts).toBeHidden();
      await page.getByText("思考过程", { exact: true }).click();
      await expect(thoughts).toBeVisible();
      await test.step("另一窗口断线后使用 Last-Event-ID 补发，再接收实时增量", async () => {
        const resume = proxy.disconnectDetail();
        try {
          await expect(peer.getByRole("alert")).toContainText("已断开");
          await fakeModel.release("browser-tail");
          await expect(answer).toHaveText("第一块文字，第二块文字");
          await expect(peerAnswer).toHaveText("第一块文字");
        } finally {
          resume();
        }
        await expect(peerAnswer).toHaveText("第一块文字，第二块文字");
        expect(proxy.lastEventID()).toMatch(/^\d+\.\d+$/);
        await expect(peer.getByRole("alert")).toHaveCount(0);
        await reloadConversation(page);
        await expect(answer).toHaveText("第一块文字，第二块文字");
        await fakeModel.release("browser-finish");
        await expect(peerAnswer).toHaveText("第一块文字，第二块文字。");
      });
      await expect(answer).toHaveText("第一块文字，第二块文字。");
      await expect(page.getByText("正在生成回答…")).toBeHidden();
      await expect(
        peerList.getByRole("link", { name: /分段回答/ }),
      ).toBeVisible();
      await peer.close();
      const completed = (
        await readFile(
          await conversationJournalPath(page, instance.dataDir),
          "utf8",
        )
      )
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line))
        .filter((record) => record.type === "item_completed");
      expect(completed).toHaveLength(2);
      expect(completed[0].run.itemCompleted.thinking).toEqual({
        text: "**分析问题**，核对条件" + finalThought,
      });
      expect(completed[1].run.itemCompleted.message.content).toEqual([
        { text: { text: "第一块文字，第二块文字。" } },
      ]);
      await reloadConversation(page);
      await expect(page.getByText("思考过程", { exact: true })).toBeVisible();
      await expect(thoughts).toBeHidden();
      await page.getByText("思考过程", { exact: true }).click();
      await expect(thoughts).toBeVisible();
      await expect(thoughts.locator("strong")).toHaveText("分析问题");
      await expect(
        thoughts.getByText(thoughtImage, { exact: true }),
      ).toBeVisible();
      await expect(thoughts.locator("img, [src]")).toHaveCount(0);
      expect(thoughtRequests).toEqual([]);

      await levels.click();
      await page.getByText("关闭思考", { exact: true }).click();
      await input.fill("检查 API Key");
      await send.click();
      await expect(page.getByRole("alert")).toContainText(
        "模型服务拒绝了 API Key",
      );
      await expect(page.getByRole("alert")).toContainText(
        "请检查模型服务的配置",
      );
      const firstRequests = await fakeModel.requests();
      expect(firstRequests).toHaveLength(2);
      expect(firstRequests[0]).toMatchObject({
        thinking: { type: "enabled" },
        reasoning_effort: "high",
      });
      const titleRequests = await fakeModel.requests("title");
      expect(titleRequests).toHaveLength(1);
      expect(titleRequests[0]).toMatchObject({
        thinking: { type: "disabled" },
        max_tokens: 256,
      });
      expect(titleRequests[0]).not.toHaveProperty("reasoning_effort");
      expect(firstRequests[1]).toMatchObject({
        thinking: { type: "disabled" },
      });
      expect(firstRequests[1]).not.toHaveProperty("reasoning_effort");

      await test.step("停止后保留未完成回答，继续时在原回答下方续写", async () => {
        await input.fill("请写一段可以停止的回答");
        await send.click();
        await expect(answer.last()).toHaveText("需要保留的半截回答");
        const stopped = page.waitForResponse(
          (response) => response.url().endsWith("/stop") && response.ok(),
          { timeout: 5000 },
        );
        await page.getByRole("button", { name: "停止", exact: true }).click();
        await stopped;
        const history = page.getByRole("log", { name: "会话内容" });
        await expect(
          history.getByText("未完成", { exact: true }),
        ).toBeVisible();
        await expect(answer.last()).toHaveText("需要保留的半截回答");
        await expect(page.getByText("正在生成回答…")).toBeHidden();
        await Promise.all(sameOriginPages.map((view) => view.close()));

        await reloadConversation(page);
        await expect(answer.last()).toHaveText("需要保留的半截回答");
        await expect(
          history.getByText("未完成", { exact: true }),
        ).toBeVisible();
        await page.getByRole("button", { name: "继续", exact: true }).click();
        await expect(history.getByText("继续", { exact: true })).toBeVisible();
        await fakeModel.release("continue-first");
        await expect(answer).toHaveText([
          "第一块文字，第二块文字。",
          "需要保留的半截回答",
          "从原处续写的回答",
        ]);
        await expect(page.getByText("正在生成回答…")).toBeHidden();
        await reloadConversation(page);
        await expect(history.getByText("继续", { exact: true })).toBeVisible();
        await expect(answer.last()).toHaveText("从原处续写的回答");
        await expect(history.getByText("从中断处接着写")).toHaveCount(0);
      });

      await test.step("只断开 SSE 时仍能停止并读取已落盘的回答", async () => {
        await input.fill("请在断开实时连接后停止");
        await send.click();
        await expect(answer.last()).toHaveText("断开实时连接前收到的内容");
        await page.evaluate(() =>
          window.dispatchEvent(new Event("test-disconnect-conversation")),
        );
        await expect(page.getByRole("alert")).toContainText("已断开");

        const stop = page.getByRole("button", { name: "停止", exact: true });
        await expect(stop).toBeEnabled({ timeout: 2000 });
        const stopped = page.waitForResponse(
          (response) =>
            response.request().method() === "POST" &&
            response.url().endsWith("/stop"),
        );
        const snapshot = page.waitForResponse(
          (response) =>
            response.request().method() === "GET" &&
            new URL(response.url()).pathname ===
              "/api" + new URL(page.url()).pathname,
        );
        await stop.click();
        expect((await stopped).status()).toBe(200);
        expect((await snapshot).status()).toBe(200);
        await expect(stop).toBeHidden();
        await expect(page.getByText("已停止", { exact: true })).toBeVisible();
        await expect(page.getByText("正在生成回答…")).toBeHidden();
        await expect(answer.last()).toContainText("断开实时连接前收到的内容");
        await expect(page.getByText("未完成", { exact: true })).toHaveCount(2);
        await page.reload();
      });

      await test.step("已受理运行写入失败时退出等待并提示存储问题", async () => {
        await input.fill("验证保存失败");
        await send.click();
        await expect(answer.last()).toHaveText("即将保存的回答");
        const path = await conversationJournalPath(page, instance.dataDir);
        await rename(path, path + ".held");
        await fakeModel.release("storage-tail");
        await expect(page.getByRole("alert")).toContainText("无法保存会话");
        await expect(page.getByText("正在生成回答…")).toBeHidden();
      });
      await test.step("自动标题失败时侧栏使用提问的前二十个字", async () => {
        const original = page.url();
        const prefix = "甲乙丙丁戊己庚辛壬癸一二三四五六七八九十";
        await page.getByRole("button", { name: "新建会话" }).click();
        await expect(page).not.toHaveURL(original);
        await input.fill(prefix + "这里不显示");
        await send.click();
        await expect(answer.last()).toHaveText("标题失败前的回答");
        await expect(
          page
            .getByRole("navigation", { name: "会话列表" })
            .getByRole("link", { name: new RegExp("^" + prefix + " ") }),
        ).toBeVisible();
      });
    } finally {
      await proxy.close();
    }
  });
});

test.describe("模型重试与诊断", () => {
  test.use({
    modelScript: {
      models: ["deepseek-flash"],
      responses: [
        {
          chunks: [
            { reasoning: "旧提示词下的思考" },
            { text: "重试前已保存的回答" },
          ],
          finishReason: "stop",
        },
        {
          chunks: [
            { reasoning: "第一次作废的思考", text: "第一次作废的内容" },
            { text: "第一处断流", beforeGate: "disconnect-first" },
          ],
          fault: { kind: "disconnect", afterChunks: 2 },
        },
        {
          chunks: [
            { text: "第二次作废的内容", beforeGate: "retry-first" },
            { text: "第二处断流", beforeGate: "disconnect-second" },
          ],
          fault: { kind: "disconnect", afterChunks: 2 },
        },
        {
          chunks: [{ text: "重连后的完整回答", beforeGate: "retry-second" }],
          finishReason: "stop",
        },
        { fault: { kind: "quotaExceeded" } },
        { fault: { kind: "http", status: 404 } },
        { fault: { kind: "http", status: 400 } },
      ],
    },
  });

  test("两次模型断流时保留本轮提示词、作废旧输出并显示重连进度", async ({
    page,
    instance,
    fakeModel,
  }) => {
    await loginToWorkspace(page);
    await fakeModel.register(page.request, "deepseek");
    await page.getByRole("button", { name: "新建会话" }).click();
    const input = page.getByRole("textbox", { name: "提问" });
    const send = page.getByRole("button", { name: "发送" });
    const answer = page.getByLabel("回答内容");
    const thoughts = page.getByLabel("思考内容");
    await input.fill("先生成一轮可回放的历史");
    await send.click();
    await expect(answer).toHaveText("重试前已保存的回答");
    await expect(
      page.getByRole("button", { name: "停止", exact: true }),
    ).toBeHidden();
    const path = await conversationJournalPath(page, instance.dataDir);
    const retryPrompt = "本轮重连使用同一份系统提示词";
    const nextPrompt = "设置变化从下一轮运行开始生效";
    await test.step("断流两次时显示重连进度，保留本轮系统提示词并丢弃作废条目", async () => {
      const setPrompt = (systemPrompt: string) =>
        page.request.put("/api/agents/default", { data: { systemPrompt } });
      expect((await setPrompt(retryPrompt)).status()).toBe(200);
      await input.fill("请在两次断流后重试");
      await send.click();
      await expect(answer.last()).toHaveText("第一次作废的内容");
      await expect(thoughts.last()).toHaveText("第一次作废的思考");
      const beforeRetry = await readFile(path, "utf8");
      expect(beforeRetry.match(/"type":"system_prompt_changed"/g)).toHaveLength(
        1,
      );
      expect(beforeRetry).toContain(`"systemPrompt":"${retryPrompt}"`);
      await fakeModel.release("disconnect-first");
      await expect(
        page.getByRole("status").filter({ hasText: "重新连接 1/5" }),
      ).toBeVisible();
      await expect(answer).toHaveCount(1);
      await expect(thoughts).toHaveCount(1);
      expect((await setPrompt(nextPrompt)).status()).toBe(200);
      await fakeModel.release("retry-first");
      await expect(answer.last()).toHaveText("第二次作废的内容");
      await fakeModel.release("disconnect-second");
      await expect(
        page.getByRole("status").filter({ hasText: "重新连接 2/5" }),
      ).toBeVisible();
      await expect(answer).toHaveCount(1);
      await reloadConversation(page);
      await expect(
        page.getByRole("status").filter({ hasText: "重新连接 2/5" }),
      ).toBeVisible();
      await fakeModel.release("retry-second");
      await expect(answer).toHaveText([
        "重试前已保存的回答",
        "重连后的完整回答",
      ]);
      await expect(
        page.getByRole("button", { name: "停止", exact: true }),
      ).toBeHidden();
      const journal = await readFile(path, "utf8");
      expect(journal.match(/"type":"retry_scheduled"/g)).toHaveLength(2);
      // 首次尝试作废思考和回答，第二次只作废回答。
      expect(journal.match(/"type":"item_invalidated"/g)).toHaveLength(3);
      expect(journal.match(/"type":"system_prompt_changed"/g)).toHaveLength(1);
      expect(journal).not.toContain(nextPrompt);
      expect(journal).not.toContain("作废的内容");
      const upstream = await fakeModel.requests();
      expect(upstream).toHaveLength(4);
      expect(upstream[1]).toMatchObject({
        messages: expect.arrayContaining([
          { role: "system", content: retryPrompt },
          expect.objectContaining({
            role: "assistant",
            content: "重试前已保存的回答",
          }),
        ]),
      });
      expect(JSON.stringify(upstream[1])).not.toContain("旧提示词下的思考");
      expect(upstream[2]).toEqual(upstream[1]);
      expect(upstream[3]).toEqual(upstream[1]);
    });

    await test.step("额度用尽、模型不存在和请求无效均给出建议", async () => {
      for (const [index, suggestion] of [
        "请检查账户额度",
        "请检查模型 ID",
        "请检查模型配置",
      ].entries()) {
        await input.fill("验证模型错误 " + index);
        await send.click();
        await expect(page.getByRole("alert")).toContainText(suggestion);
        const upstream = await fakeModel.requests();
        expect(upstream).toHaveLength(5 + index);
        expect(upstream[4 + index]).toMatchObject({
          messages: expect.arrayContaining([
            { role: "system", content: nextPrompt },
          ]),
        });
        const journal = await readFile(path, "utf8");
        expect(journal.match(/"type":"retry_scheduled"/g)).toHaveLength(2);
      }
    });
  });
});

test.describe("模型服务熔断", () => {
  test.use({
    modelScript: {
      models: ["deepseek-flash"],
      responses: [
        ...Array.from({ length: 5 }, () => ({
          fault: { kind: "http", status: 500 },
        })),
      ],
    },
  });

  test("模型服务设置显示该服务的熔断状态", async ({ page, fakeModel }) => {
    const token = await issueLoginToken(page.request);
    expect(
      (await page.request.post("/login", { data: { token } })).status(),
    ).toBe(200);
    await page.goto("/settings");
    const status = page.getByRole("region", {
      name: "模型服务",
      exact: true,
    });
    await expect(status.getByText("还没有模型服务。")).toBeVisible();
    const registration = await page.request.post("/api/models/providers", {
      data: {
        name: "熔断演示模型",
        modelId: "browser-model",
        protocol: "MODEL_PROTOCOL_CHAT_COMPLETIONS",
        baseUrl: fakeModel.baseUrl,
        retryPolicy: { maxAttemptsBeforeOutput: 0 },
      },
    });
    expect(registration.status()).toBe(201);
    await page.reload();
    await expect(
      status.getByText("熔断演示模型", { exact: true }),
    ).toBeVisible();
    await expect(status.getByText("未熔断", { exact: true })).toBeVisible();
    await page.getByRole("link", { name: "会话", exact: true }).click();
    await page.getByRole("button", { name: "新建会话" }).click();
    for (let attempt = 1; attempt <= 5; attempt++) {
      await page
        .getByRole("textbox", { name: "提问" })
        .fill("验证第 " + attempt + " 次服务故障");
      const asked = page.waitForResponse(
        (response) =>
          response.url().endsWith("/ask") &&
          response.request().method() === "POST",
      );
      await page.getByRole("button", { name: "发送" }).click();
      expect((await asked).status()).toBe(202);
      await expect(page.getByRole("alert")).toContainText(
        "模型服务暂时无法处理请求",
      );
      await expect
        .poll(async () => (await fakeModel.requests()).length)
        .toBe(attempt);
    }
    await page.getByRole("link", { name: "设置", exact: true }).click();
    await expect(
      status.getByText("已熔断 · 后台请求暂停", { exact: true }),
    ).toBeVisible();
  });
});

test.describe("会话分支与模型", () => {
  test.use({
    modelScript: {
      models: ["deepseek-flash", "plain-model"],
      responses: [
        { chunks: [{ text: "第一条回答" }], finishReason: "stop" },
        {
          chunks: [{ text: "编辑后的回答", beforeGate: "edit-first" }],
          finishReason: "stop",
        },
        { chunks: [{ text: "重新生成的回答" }], finishReason: "stop" },
        { chunks: [{ text: "来自第二个模型" }], finishReason: "stop" },
        { chunks: [{ text: "恢复后回答" }], finishReason: "stop" },
        {
          chunks: [
            { text: "停止前不应出现", beforeGate: "stop-before-answer" },
          ],
          finishReason: "stop",
        },
        { chunks: [{ text: "停止后重新生成" }], finishReason: "stop" },
      ],
    },
  });

  test("编辑、重新生成和切换模型可在会话页面完成", async ({
    page,
    instance,
    fakeModel,
  }) => {
    const proxy = await conversationStreamProxy(instance.url);
    const peer = await page.context().newPage();
    try {
      const token = await issueLoginToken(page.request);
      expect(
        (await page.request.post("/login", { data: { token } })).status(),
      ).toBe(200);
      const peerToken = await issueLoginToken(peer.request, proxy.origin);
      expect(
        (
          await peer.request.post(proxy.origin + "/login", {
            data: { token: peerToken },
          })
        ).status(),
      ).toBe(200);
      await waitForPluginReady(page.request, "/api/models/providers");
      const providers: string[] = [];
      for (const { name, modelId, preset } of [
        {
          name: "第一服务",
          modelId: "deepseek-flash",
          preset: "deepseek",
        },
        { name: "第二服务", modelId: "plain-model" },
      ]) {
        const registration = await page.request.post("/api/models/providers", {
          data: {
            name,
            modelId,
            preset,
            protocol: "MODEL_PROTOCOL_CHAT_COMPLETIONS",
            baseUrl: fakeModel.baseUrl,
          },
        });
        expect(registration.status()).toBe(201);
        const registered: { data: { provider: { id: string } } } =
          await registration.json();
        const providerPath =
          "/api/models/providers/" + registered.data.provider.id;
        providers.push(providerPath);
        expect(
          (
            await page.request.put(
              providerPath + "/models?modelId=" + modelId,
              {
                data: {
                  name: "同名模型",
                  isEnabled: true,
                  confirmCapabilities: true,
                },
              },
            )
          ).status(),
        ).toBe(200);
      }
      await page.goto("/");
      await page.getByRole("button", { name: "新建会话" }).click();
      await expect(page).toHaveURL(/\/conversations\/[^/]+$/);
      const detail = new URL(page.url()).pathname;
      const peerSubscribed = peer.waitForResponse(
        (response) =>
          new URL(response.url()).pathname === "/api" + detail + "/events" &&
          response.ok(),
      );
      await peer.goto(proxy.origin + detail);
      await peerSubscribed;

      const input = page.getByRole("textbox", { name: "提问", exact: true });
      const send = page.getByRole("button", { name: "发送", exact: true });
      const thinking = page.getByRole("combobox", { name: "思考档位" });
      const picker = page.getByRole("combobox", { name: "会话模型" });
      const answers = page.getByLabel("回答内容");
      const peerAnswers = peer.getByLabel("回答内容");
      const branches = page.getByRole("group", { name: "会话分支" });
      const peerBranches = peer.getByRole("group", { name: "会话分支" });
      const messages = page.getByRole("log", { name: "会话内容" });
      const answerLabel = (text: string, label: string) =>
        messages
          .getByRole("group", { name: "回答", exact: true })
          .filter({ has: answers.filter({ hasText: text }) })
          .getByText(label, { exact: true });
      await thinking.click();
      await page.getByText("high", { exact: true }).click();
      await input.fill("第一条提问");
      await send.click();
      await expect(answers).toHaveText(["第一条回答"]);
      await expect(
        answerLabel("第一条回答", "同名模型 · 第一服务"),
      ).toBeVisible();

      await page.getByRole("button", { name: "编辑提问" }).click();
      await page
        .getByRole("textbox", { name: "编辑提问" })
        .fill("编辑后的提问");
      await page.getByRole("button", { name: "保存并生成" }).click();
      await expect(branches).toContainText("2/2");
      await expect(peerBranches).toContainText("2/2");
      await expect(page.getByText("正在生成回答…")).toBeVisible();
      await expect(answers).toHaveCount(0);
      await fakeModel.release("edit-first");
      await expect(answers).toHaveText(["编辑后的回答"]);
      await expect(peerAnswers).toHaveText(["编辑后的回答"]);

      await page.getByRole("button", { name: "重新生成" }).click();
      await expect(branches).toContainText("3/3");
      await expect(answers).toHaveText(["重新生成的回答"]);
      await expect(page.getByLabel("提问内容")).toHaveText(["编辑后的提问"]);
      await expect(peerAnswers).toHaveText(["重新生成的回答"]);

      // 详情快照可以先显示回答。断线前等另一窗口接上这次分支的事件流。
      const snapshot = await page.request.get("/api" + detail);
      expect(snapshot.ok()).toBe(true);
      const { data }: { data: { viewRevision: string } } =
        await snapshot.json();
      await expect.poll(proxy.detailViewRevision).toBe(data.viewRevision);
      const resume = proxy.disconnectDetail();
      try {
        await expect(peer.getByRole("alert")).toContainText("已断开");
        await branches.getByRole("button", { name: "上一分支" }).click();
        await expect(answers).toHaveText(["编辑后的回答"]);
        await branches.getByRole("button", { name: "上一分支" }).click();
        await expect(branches).toContainText("1/3");
        await expect(answers).toHaveText(["第一条回答"]);
        await expect(page.getByLabel("提问内容")).toHaveText(["第一条提问"]);
        await expect(peerAnswers).toHaveText(["重新生成的回答"]);
      } finally {
        resume();
      }
      await expect(peerBranches).toContainText("1/3");
      await expect(peerAnswers).toHaveText(["第一条回答"]);

      expect((await page.request.post("/api/conversations")).status()).toBe(
        201,
      );
      const listLinks = [
        page.getByRole("navigation", { name: "会话列表" }).getByRole("link"),
        peer.getByRole("navigation", { name: "会话列表" }).getByRole("link"),
      ];
      for (const links of listLinks) {
        await expect(links).toHaveCount(2);
        await expect(links.last()).toHaveAttribute("href", detail);
      }
      await picker.click();
      const switched = page.waitForResponse(
        (response) =>
          response.url().endsWith("/model") &&
          response.request().method() === "PUT",
      );
      await page.getByText("同名模型 · 第二服务", { exact: true }).click();
      expect((await switched).status()).toBe(200);
      await expect(thinking).toBeHidden();
      await expect(
        peer.getByRole("combobox", { name: "思考档位" }),
      ).toBeHidden();
      for (const links of listLinks) {
        await expect(links.last()).toHaveAttribute("href", detail);
      }
      await input.fill("给第二个模型的提问");
      await send.click();
      await expect(answers).toHaveText(["第一条回答", "来自第二个模型"]);
      await expect(
        answerLabel("第一条回答", "同名模型 · 第一服务"),
      ).toBeVisible();
      await expect(
        answerLabel("来自第二个模型", "同名模型 · 第二服务"),
      ).toBeVisible();
      await expect(send).toBeDisabled();

      expect((await page.request.delete(providers[1])).status()).toBe(200);
      await page.reload();
      await expect(
        page.getByText("plain-model（不可用）", { exact: true }),
      ).toBeVisible();
      await picker.click();
      const switchedBack = page.waitForResponse(
        (response) =>
          response.url().endsWith("/model") &&
          response.request().method() === "PUT",
      );
      await page
        .locator(".ant-select-dropdown")
        .getByText("同名模型 · 第一服务", { exact: true })
        .click();
      expect((await switchedBack).status()).toBe(200);
      await expect(thinking).toBeVisible();
      await input.fill("改选后继续对话");
      await send.click();
      await expect(answers).toHaveText([
        "第一条回答",
        "来自第二个模型",
        "恢复后回答",
      ]);
      await expect(
        answerLabel("第一条回答", "同名模型 · 第一服务"),
      ).toBeVisible();
      await expect(
        answerLabel("来自第二个模型", "同名模型 · 第二服务"),
      ).toBeVisible();
      await expect(
        answerLabel("恢复后回答", "同名模型 · 第一服务"),
      ).toBeVisible();

      await input.fill("首块回答前停止");
      await send.click();
      await expect
        .poll(async () => (await fakeModel.requests()).length)
        .toBe(6);
      await page.getByRole("button", { name: "停止", exact: true }).click();
      const regenerate = page.getByRole("button", {
        name: "重新生成本次回答",
      });
      await expect(regenerate).toBeVisible();
      await expect(answers).toHaveCount(3);
      await page.reload();
      await regenerate.click();
      await expect(branches).toContainText("4/4");
      await expect(answers).toHaveText([
        "第一条回答",
        "来自第二个模型",
        "恢复后回答",
        "停止后重新生成",
      ]);
      await expect(
        page.getByLabel("提问内容").filter({ hasText: "首块回答前停止" }),
      ).toHaveCount(1);
    } finally {
      await peer.close();
      await proxy.close();
    }
  });
});

test.describe("会话压缩", () => {
  test.use({
    modelScript: {
      responses: [
        { chunks: [{ text: "原始回答" }], finishReason: "stop" },
        {
          chunks: [{ text: "停止后不得出现", beforeGate: "stop-first" }],
          finishReason: "stop",
        },
        { chunks: [{ text: "重新生成的回答" }], finishReason: "stop" },
      ],
      compactionResponses: [
        { chunks: [{ text: "可接续的会话摘要", beforeGate: "summary" }] },
        { chunks: [{ text: "停止后压缩的摘要" }] },
      ],
    },
  });

  test("手动压缩在两个窗口标记位置并可展开摘要", async ({
    page,
    context,
    fakeModel,
  }) => {
    await loginToWorkspace(page);
    await fakeModel.register(page.request);
    await page.getByRole("button", { name: "新建会话" }).click();
    await expect(page).toHaveURL(/\/conversations\/[\da-f-]+$/);
    await page.getByRole("textbox", { name: "提问" }).fill("原始提问");
    await page.getByRole("button", { name: "发送" }).click();
    await expect(page.getByLabel("回答内容")).toHaveText("原始回答");
    const peer = await context.newPage();
    await peer.goto(page.url());
    await expect(peer.getByLabel("回答内容")).toHaveText("原始回答");
    await page.getByRole("button", { name: "压缩", exact: true }).click();
    await expect(peer.getByText("正在压缩上下文…")).toBeVisible();
    await expect(
      peer.getByRole("button", { name: "压缩", exact: true }),
    ).toBeDisabled();
    await fakeModel.release("summary");
    for (const window of [page, peer]) {
      const marker = window.getByText("已压缩上下文", { exact: true });
      await expect(marker).toBeVisible();
      await expect(window.getByLabel("压缩摘要")).toBeHidden();
      await marker.click();
      await expect(window.getByLabel("压缩摘要")).toHaveText(
        "可接续的会话摘要",
      );
      await expect(window.getByLabel("提问内容")).toHaveText("原始提问");
      await expect(window.getByLabel("回答内容")).toHaveText("原始回答");
    }
    await peer.reload();
    await peer.getByText("已压缩上下文", { exact: true }).click();
    await expect(peer.getByLabel("压缩摘要")).toHaveText("可接续的会话摘要");

    await page.getByRole("textbox", { name: "提问" }).fill("等待首个回答");
    await page.getByRole("button", { name: "发送" }).click();
    await expect.poll(async () => (await fakeModel.requests()).length).toBe(2);
    await page.getByRole("button", { name: "停止", exact: true }).click();
    const regenerate = page.getByRole("button", { name: "重新生成本次回答" });
    await expect(regenerate).toBeVisible();
    await page.getByRole("button", { name: "压缩", exact: true }).click();
    await expect(page.getByText("已压缩上下文", { exact: true })).toHaveCount(
      2,
    );
    await expect(regenerate).toBeVisible();
    await page.reload();
    await regenerate.click();
    await expect(page.getByLabel("回答内容")).toHaveText([
      "原始回答",
      "重新生成的回答",
    ]);
    await expect(page.getByLabel("提问内容")).toHaveText([
      "原始提问",
      "等待首个回答",
    ]);
    expect(await fakeModel.requests("compaction")).toHaveLength(2);
  });
});

async function loginToWorkspace(page: Page) {
  const token = await issueLoginToken(page.request);
  expect(
    (await page.request.post("/login", { data: { token } })).status(),
  ).toBe(200);

  await page.goto("/");
  await expect(page).toHaveURL(/\/conversations$/);
  await expect(
    page.getByRole("heading", { name: "会话", exact: true }),
  ).toBeVisible();
}

async function conversationJournalPath(page: Page, dataDir: string) {
  const id = new URL(page.url()).pathname.split("/").at(-1);
  const root = join(dataDir, "plugins", "conversations", "files", "sessions");
  const file = (await readdir(root, { recursive: true })).find((name) =>
    name.endsWith(id + ".jsonl"),
  );
  if (!file) throw new Error("找不到当前会话的日志文件");
  return join(root, file);
}

async function reloadConversation(page: Page) {
  const snapshotURL = new URL(
    "/api" + new URL(page.url()).pathname,
    page.url(),
  );
  const [snapshot] = await Promise.all([
    page.waitForResponse(
      (response) =>
        response.request().method() === "GET" &&
        response.url() === snapshotURL.href &&
        response.ok(),
    ),
    page.reload(),
  ]);
  expect(await snapshot.finished()).toBeNull();
}

// 保留真实的 HTTP 流，只在测试指定时结束另一窗口的会话连接。
async function conversationStreamProxy(origin: string) {
  let detail:
    { response: ServerResponse; viewRevision: string | null } | undefined;
  let pauseDetail: Promise<void> | undefined;
  let lastEventID: string | undefined;
  const upstream = new URL(origin);
  const server = createServer((incoming, outgoing) => {
    const url = new URL(incoming.url ?? "/", upstream);
    const isDetail = /^\/api\/conversations\/[^/]+\/events$/.test(url.pathname);
    const connect = () => {
      if (outgoing.destroyed) return;
      const forward = request(
        url,
        {
          method: incoming.method,
          headers: { ...incoming.headers, host: upstream.host },
        },
        (response) => {
          if (isDetail && !outgoing.destroyed && response.statusCode === 200) {
            detail = {
              response: outgoing,
              viewRevision: url.searchParams.get("viewRevision"),
            };
          }
          outgoing.writeHead(response.statusCode ?? 502, response.headers);
          outgoing.flushHeaders();
          response.on("error", (error) => outgoing.destroy(error));
          response.pipe(outgoing);
        },
      );
      forward.on("error", (error) => outgoing.destroy(error));
      outgoing.on("close", () => {
        if (detail?.response === outgoing) detail = undefined;
        forward.destroy();
      });
      incoming.pipe(forward);
    };
    if (isDetail) {
      const header = incoming.headers["last-event-id"];
      lastEventID = typeof header === "string" ? header : undefined;
      if (pauseDetail) {
        void pauseDetail.then(connect);
        return;
      }
    }
    connect();
  });
  await new Promise<void>((resolve, reject) => {
    server.once("error", reject);
    server.listen(0, "127.0.0.1", resolve);
  });
  const address = server.address();
  if (!address || typeof address === "string")
    throw new Error("未获得测试代理端口");
  return {
    origin: "http://127.0.0.1:" + address.port,
    detailViewRevision: () => detail?.viewRevision,
    disconnectDetail() {
      if (!detail) throw new Error("另一窗口尚未建立会话流");
      let resume = () => {};
      pauseDetail = new Promise<void>((resolve) => (resume = resolve));
      detail.response.end();
      return () => {
        pauseDetail = undefined;
        resume();
      };
    },
    lastEventID: () => lastEventID,
    close: () =>
      new Promise<void>((resolve, reject) => {
        server.close((error) => (error ? reject(error) : resolve()));
        server.closeAllConnections();
      }),
  };
}
