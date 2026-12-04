import { spawn } from "node:child_process";
import { readFile, readdir, rename, writeFile } from "node:fs/promises";
import { createServer, request, type ServerResponse } from "node:http";
import { join, resolve } from "node:path";
import { expect } from "@playwright/test";
import { test, withConsole } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

test("日常会话支持流式回答、停止、继续、重连和模型错误提示", async ({
  page,
  instance,
}) => {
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
  const script = join(instance.dataDir, "conversation-model.json");
  await writeFile(
    script,
    JSON.stringify({
      models: ["deepseek-flash"],
      responses: [
        {
          chunks: [
            { reasoning: "分析问题" },
            { reasoning: "，核对条件", beforeGate: "thinking-tail" },
            { reasoning: "，再确认", beforeGate: "thinking-finish" },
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
        ...Array.from({ length: 5 }, () => ({
          fault: { kind: "http", status: 500 },
        })),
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
      ],
    }),
    "utf8",
  );
  const proxy = await conversationStreamProxy(instance.url);
  const process = spawn(
    resolve("bin/fakemodel-e2e.exe"),
    ["--script", script, "--control"],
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
      .toBe(200);
    const registration = await page.request.post("/api/models/providers", {
      data: {
        name: "浏览器假模型",
        preset: "deepseek",
        modelId: "deepseek-flash",
        apiKey: "browser-fake-key",
        protocol: "MODEL_PROTOCOL_CHAT_COMPLETIONS",
        baseUrl: "http://" + address.trim(),
      },
    });
    expect(registration.status()).toBe(201);
    expect(await registration.text()).not.toContain("browser-fake-key");

    const peer = await page.context().newPage();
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
        const views = await Promise.all(
          [0, 1].map(async () => {
            const view = await page.context().newPage();
            const connected = view.waitForResponse(
              (response) =>
                new URL(response.url()).pathname ===
                  "/api" + new URL(detail).pathname + "/events" &&
                response.ok(),
              { timeout: 5000 },
            );
            await view.goto(detail);
            await connected;
            return view;
          }),
        );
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
    const release = async (name: string) => {
      const response = await fetch(
        "http://" + address.trim() + "/__fakemodel/gates/" + name + "/release",
        { method: "POST" },
      );
      expect(response.status).toBe(204);
    };
    const requests = async (): Promise<unknown[]> => {
      const response = await fetch(
        "http://" + address.trim() + "/__fakemodel/requests",
      );
      expect(response.ok).toBeTruthy();
      return response.json();
    };
    const journalPath = async () => {
      const id = new URL(page.url()).pathname.split("/").at(-1);
      const root = join(
        instance.dataDir,
        "plugins",
        "conversations",
        "files",
        "sessions",
      );
      const file = (await readdir(root, { recursive: true })).find((name) =>
        name.endsWith(id + ".jsonl"),
      );
      if (!file) throw new Error("找不到当前会话的日志文件");
      return join(root, file);
    };
    const thoughts = page.getByLabel("思考内容");
    const peerThoughts = peer.getByLabel("思考内容");
    await expect(thoughts).toBeVisible();
    await expect(thoughts).toHaveText("分析问题");
    await expect(peerThoughts).toHaveText("分析问题");
    await expect(answer).toHaveCount(0);

    await test.step("断线补发思考增量，刷新后从条目快照接续同一段思考", async () => {
      const resume = proxy.disconnectDetail();
      try {
        await expect(peer.getByRole("alert")).toContainText("已断开");
        await release("thinking-tail");
        await expect(thoughts).toHaveText("分析问题，核对条件");
        await expect(peerThoughts).toHaveText("分析问题");
      } finally {
        resume();
      }
      await expect(peerThoughts).toHaveText("分析问题，核对条件");
      expect(proxy.lastEventID()).toMatch(/^\d+\.\d+$/);

      await peer.reload();
      await expect(peer.getByText("正在思考", { exact: true })).toBeVisible();
      await expect(peerThoughts).toBeVisible();
      await expect(peerThoughts).toHaveText("分析问题，核对条件");
      await expect(peerAnswer).toHaveCount(0);
      await release("thinking-finish");
      await expect(thoughts).toHaveText("分析问题，核对条件，再确认");
      await expect(peerThoughts).toHaveText("分析问题，核对条件，再确认");
      await expect(peerThoughts).toHaveCount(1);
    });

    await release("answer-head");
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
        await release("browser-tail");
        await expect(answer).toHaveText("第一块文字，第二块文字");
        await expect(peerAnswer).toHaveText("第一块文字");
      } finally {
        resume();
      }
      await expect(peerAnswer).toHaveText("第一块文字，第二块文字");
      expect(proxy.lastEventID()).toMatch(/^\d+\.\d+$/);
      await expect(peer.getByRole("alert")).toHaveCount(0);
      await page.reload();
      await expect(answer).toHaveText("第一块文字，第二块文字");
      await release("browser-finish");
      await expect(peerAnswer).toHaveText("第一块文字，第二块文字。");
    });
    await expect(answer).toHaveText("第一块文字，第二块文字。");
    await expect(page.getByText("正在生成回答…")).toBeHidden();
    await peer.close();
    const completed = (await readFile(await journalPath(), "utf8"))
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line))
      .filter((record) => record.type === "item_completed");
    expect(completed).toHaveLength(2);
    expect(completed[0].run.itemCompleted.thinking).toEqual({
      text: "分析问题，核对条件，再确认",
    });
    expect(completed[1].run.itemCompleted.message.content).toEqual([
      { text: { text: "第一块文字，第二块文字。" } },
    ]);
    await page.reload();
    await expect(page.getByText("思考过程", { exact: true })).toBeVisible();
    await expect(thoughts).toBeHidden();
    await page.getByText("思考过程", { exact: true }).click();
    await expect(thoughts).toBeVisible();

    await levels.click();
    await page.getByText("关闭思考", { exact: true }).click();
    await input.fill("检查 API Key");
    await send.click();
    await expect(page.getByRole("alert")).toContainText(
      "模型服务拒绝了 API Key",
    );
    await expect(page.getByRole("alert")).toContainText("请检查模型服务的配置");
    const firstRequests = await requests();
    expect(firstRequests).toHaveLength(2);
    expect(firstRequests[0]).toMatchObject({
      thinking: { type: "enabled" },
      reasoning_effort: "high",
    });
    expect(firstRequests[1]).toMatchObject({ thinking: { type: "disabled" } });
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
      await expect(history.getByText("未完成", { exact: true })).toBeVisible();
      await expect(answer.last()).toHaveText("需要保留的半截回答");
      await expect(page.getByText("正在生成回答…")).toBeHidden();
      await Promise.all(sameOriginPages.map((view) => view.close()));

      await page.reload();
      await expect(answer.last()).toHaveText("需要保留的半截回答");
      await expect(history.getByText("未完成", { exact: true })).toBeVisible();
      await page.getByRole("button", { name: "继续", exact: true }).click();
      await expect(history.getByText("继续", { exact: true })).toBeVisible();
      await release("continue-first");
      await expect(answer).toHaveText([
        "第一块文字，第二块文字。",
        "需要保留的半截回答",
        "从原处续写的回答",
      ]);
      await expect(page.getByText("正在生成回答…")).toBeHidden();
      await page.reload();
      await expect(history.getByText("继续", { exact: true })).toBeVisible();
      await expect(answer.last()).toHaveText("从原处续写的回答");
      await expect(history.getByText("从中断处接着写")).toHaveCount(0);
    });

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
      const path = await journalPath();
      const beforeRetry = await readFile(path, "utf8");
      expect(beforeRetry.match(/"type":"system_prompt_changed"/g)).toHaveLength(
        1,
      );
      expect(beforeRetry).toContain(`"systemPrompt":"${retryPrompt}"`);
      await release("disconnect-first");
      await expect(
        page.getByRole("status").filter({ hasText: "重新连接 1/5" }),
      ).toBeVisible();
      await expect(answer).toHaveCount(3);
      await expect(thoughts).toHaveCount(1);
      expect((await setPrompt(nextPrompt)).status()).toBe(200);
      await release("retry-first");
      await expect(answer.last()).toHaveText("第二次作废的内容");
      await release("disconnect-second");
      await expect(
        page.getByRole("status").filter({ hasText: "重新连接 2/5" }),
      ).toBeVisible();
      await expect(answer).toHaveCount(3);
      await page.reload();
      await expect(
        page.getByRole("status").filter({ hasText: "重新连接 2/5" }),
      ).toBeVisible();
      await release("retry-second");
      await expect(answer).toHaveText([
        "第一块文字，第二块文字。",
        "需要保留的半截回答",
        "从原处续写的回答",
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
      const upstream = await requests();
      expect(upstream).toHaveLength(7);
      expect(upstream[4]).toMatchObject({
        messages: expect.arrayContaining([
          { role: "system", content: retryPrompt },
        ]),
      });
      expect(upstream[5]).toEqual(upstream[4]);
      expect(upstream[6]).toEqual(upstream[4]);
    });

    await test.step("额度用尽、模型不存在和请求无效均给出建议", async () => {
      const path = await journalPath();
      for (const [index, suggestion] of [
        "请检查账户额度",
        "请检查模型 ID",
        "请检查模型配置",
      ].entries()) {
        await input.fill("验证模型错误 " + index);
        await send.click();
        await expect(page.getByRole("alert")).toContainText(suggestion);
        const upstream = await requests();
        expect(upstream).toHaveLength(8 + index);
        expect(upstream[7 + index]).toMatchObject({
          messages: expect.arrayContaining([
            { role: "system", content: nextPrompt },
          ]),
        });
        const journal = await readFile(path, "utf8");
        expect(journal.match(/"type":"retry_scheduled"/g)).toHaveLength(2);
      }
    });

    await test.step("模型服务设置显示该服务的熔断状态", async () => {
      await withConsole(async ({ url }) => {
        const circuit = await page.context().newPage();
        try {
          const token = await issueLoginToken(circuit.request, url);
          expect(
            (
              await circuit.request.post(url + "/login", { data: { token } })
            ).status(),
          ).toBe(200);
          await circuit.goto(url + "/settings");
          const status = circuit.getByRole("region", {
            name: "模型服务",
            exact: true,
          });
          await expect(status.getByText("还没有模型服务。")).toBeVisible();
          const registration = await circuit.request.post(
            url + "/api/models/providers",
            {
              data: {
                name: "熔断演示模型",
                modelId: "browser-model",
                protocol: "MODEL_PROTOCOL_CHAT_COMPLETIONS",
                baseUrl: "http://" + address.trim(),
                retryPolicy: { maxAttemptsBeforeOutput: 0 },
              },
            },
          );
          expect(registration.status()).toBe(201);
          await circuit.reload();
          await expect(
            status.getByText("熔断演示模型", { exact: true }),
          ).toBeVisible();
          await expect(
            status.getByText("未熔断", { exact: true }),
          ).toBeVisible();
          await circuit
            .getByRole("link", { name: "会话", exact: true })
            .click();
          await circuit.getByRole("button", { name: "新建会话" }).click();
          for (let attempt = 1; attempt <= 5; attempt++) {
            await circuit
              .getByRole("textbox", { name: "提问" })
              .fill("验证第 " + attempt + " 次服务故障");
            const asked = circuit.waitForResponse(
              (response) =>
                response.url().endsWith("/ask") &&
                response.request().method() === "POST",
            );
            await circuit.getByRole("button", { name: "发送" }).click();
            expect((await asked).status()).toBe(202);
            await expect(circuit.getByRole("alert")).toContainText(
              "模型服务暂时无法处理请求",
            );
            await expect
              .poll(async () => (await requests()).length)
              .toBe(10 + attempt);
          }
          await circuit
            .getByRole("link", { name: "设置", exact: true })
            .click();
          await expect(
            status.getByText("已熔断 · 后台请求暂停", { exact: true }),
          ).toBeVisible();
        } finally {
          await circuit.close();
        }
      });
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
      const path = await journalPath();
      await rename(path, path + ".held");
      await release("storage-tail");
      await expect(page.getByRole("alert")).toContainText("无法保存会话");
      await expect(page.getByText("正在生成回答…")).toBeHidden();
    });
  } finally {
    process.kill();
    await Promise.all([exited, proxy.close()]);
    if (diagnostics) {
      await test.info().attach("假模型服务诊断", {
        body: diagnostics,
        contentType: "text/plain",
      });
    }
  }
});

// 保留真实的 HTTP 流，只在测试指定时结束另一窗口的会话连接。
async function conversationStreamProxy(origin: string) {
  let detail: ServerResponse | undefined;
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
          if (isDetail) detail = outgoing;
          outgoing.writeHead(response.statusCode ?? 502, response.headers);
          outgoing.flushHeaders();
          response.on("error", (error) => outgoing.destroy(error));
          response.pipe(outgoing);
        },
      );
      forward.on("error", (error) => outgoing.destroy(error));
      outgoing.on("close", () => forward.destroy());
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
    disconnectDetail() {
      if (!detail) throw new Error("另一窗口尚未建立会话流");
      let resume = () => {};
      pauseDetail = new Promise<void>((resolve) => (resume = resolve));
      detail.end();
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
