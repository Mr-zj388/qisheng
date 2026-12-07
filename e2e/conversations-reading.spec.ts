import { expect, type Page } from "@playwright/test";
import type { GetThemePreferenceResponseJson } from "../gen/ts/proto/shell/v1/theme_preference_pb";
import { test as conversationTest } from "./fakemodel.fixture";
import { issueLoginToken } from "./login.fixture";

const test = conversationTest.extend<{ loginClient: "desktop" | undefined }>({
  loginClient: [undefined, { option: true }],
});

async function newConversation(page: Page) {
  const previous = page.url();
  await page.getByRole("button", { name: "新建会话" }).click();
  await expect(page).not.toHaveURL(previous);
  await expect(page).toHaveURL(/\/conversations\/[\da-f-]+$/);
  await expect(page.getByRole("log", { name: "会话内容" })).toBeVisible();
  await expect(page.getByText("正在读取会话…")).toBeHidden();
  return new URL(page.url()).pathname;
}

test.beforeEach(async ({ page, fakeModel, loginClient }) => {
  const token = await issueLoginToken(page.request, "", loginClient);
  expect((await page.request.post("/login", { data: { token } })).ok()).toBe(
    true,
  );
  await page.goto("/");
  await expect(page).toHaveURL(/\/conversations$/);
  await fakeModel.register(page.request);
  await newConversation(page);
});

test.describe("流式 Markdown", () => {
  const code = 'const answer = "' + "长代码行".repeat(90) + '";';
  test.use({
    modelScript: {
      responses: [
        {
          chunks: [
            { text: "# 示例\n\n```javascript\n" + code, beforeGate: "code" },
            {
              text: "\n```\n\n表格如下。\n\n| 名称 | 值 |\n",
              beforeGate: "table",
            },
            {
              text: "| --- | --- |\n| 答案 | 42 |\n\n- [x] 已核对\n- [ ] 待核对",
              beforeGate: "finish",
            },
          ],
          finishReason: "stop",
        },
      ],
    },
  });

  test("显示即时占位，保持未闭合代码和表格的布局，完成后高亮并可复制", async ({
    context,
    page,
    fakeModel,
  }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    const viewport = page.getByRole("log", { name: "会话内容" });
    const input = page.getByRole("textbox", { name: "提问" });
    const pending = page.getByText("正在生成回答…");
    const answer = page.getByLabel("回答内容");

    // 保持请求悬挂，确认占位由提交动作本身触发。
    let allowAsk = () => {};
    const waiting = new Promise<void>((resolve) => (allowAsk = resolve));
    const requested = page.waitForRequest("**/api/conversations/*/ask");
    await page.route("**/api/conversations/*/ask", async (route) => {
      await waiting;
      await route.continue();
    });
    await input.fill("请用代码与表格回答");
    try {
      await page.getByRole("button", { name: "发送" }).click();
      await requested;
      await expect(pending).toBeVisible();
      await expect(answer).toHaveCount(0);
    } finally {
      allowAsk();
    }

    await fakeModel.release("code");
    await expect(answer.getByRole("heading", { name: "示例" })).toBeVisible();
    const codeBlock = answer.locator("pre code");
    await expect(codeBlock).toHaveText(code);
    expect(
      await viewport.evaluate(
        (element) => element.scrollWidth - element.clientWidth,
      ),
    ).toBeLessThanOrEqual(1);
    await expect(input).toBeInViewport();

    await fakeModel.release("table");
    await expect(answer.getByText("表格如下。")).toBeVisible();
    await expect(answer.getByRole("table")).toHaveCount(0);
    await expect(codeBlock).toHaveText(code);
    await expect(input).toBeInViewport();

    await fakeModel.release("finish");
    await expect(pending).toBeHidden();
    await expect(
      answer.getByRole("columnheader", { name: "名称" }),
    ).toBeVisible();
    await expect(answer.getByRole("cell", { name: "42" })).toBeVisible();
    const tasks = answer.getByRole("checkbox");
    await expect(tasks).toHaveCount(2);
    await expect(tasks.first()).toBeChecked();
    await expect(tasks.last()).not.toBeChecked();
    await expect(tasks.first()).toBeDisabled();
    const keyword = codeBlock.getByText("const", { exact: true });
    await expect(keyword).toHaveCSS("color", "rgb(124, 50, 148)");
    await answer.getByRole("button", { name: "复制代码" }).click();
    await expect(answer.getByRole("button", { name: "已复制" })).toBeVisible();
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(
      code,
    );
  });
});

test.describe("回答占位性能", () => {
  const warmupCount = 2;
  const sampleCount = 5;
  test.use({
    modelScript: {
      responses: Array.from({ length: warmupCount + sampleCount }, () => ({
        chunks: [{ text: "已收到" }],
        finishReason: "stop",
      })),
    },
  });

  test("预热后提交到占位的中位数不超过 100 毫秒", async ({ page }) => {
    const elapsed: number[] = [];
    const send = page.getByRole("button", { name: "发送" });
    const answer = page.getByLabel("回答内容");
    for (let index = 0; index < warmupCount + sampleCount; index++) {
      await page.getByRole("textbox", { name: "提问" }).fill("验证占位");
      await expect(send).toBeEnabled();
      const elapsedMs = await send.evaluate(
        (button: HTMLButtonElement) =>
          new Promise<number>((resolve) => {
            const observer = new MutationObserver(() => {
              const status = document.querySelector(
                '[role="log"] [role="status"]',
              );
              if (status?.textContent !== "正在生成回答…") return;
              observer.disconnect();
              resolve(performance.now() - submittedAt);
            });
            observer.observe(document.body, {
              childList: true,
              subtree: true,
            });
            const submittedAt = performance.now();
            button.click();
          }),
      );
      if (index >= warmupCount) elapsed.push(elapsedMs);
      await expect(answer).toHaveCount(index + 1);
      await expect(page.getByText("正在生成回答…")).toBeHidden();
    }
    const median = [...elapsed].sort((a, b) => a - b)[
      Math.floor(sampleCount / 2)
    ];
    expect(
      median,
      `占位耗时样本（毫秒） ${elapsed.join("、")}`,
    ).toBeLessThanOrEqual(100);
  });
});

test.describe("回答中的外部资源", () => {
  const external = "https://reading.example.test";
  const escapedImage = `<img src="${external}/escaped.png">`;
  const entityVideo = `<video src="${external}/entity.mp4">`;
  test.use({
    modelScript: {
      responses: [
        {
          chunks: [
            {
              text: '第一段已到达。\n\n<script>document.body.dataset.answerScript = "executed"</scr',
            },
            {
              text: [
                'ipt>\n\n<button onclick="document.body.dataset.answerClick = 1">带事件的原始标签</button>\n\n',
                `<img src="${external}/raw.png" onerror="document.body.dataset.answerImage = 1">\n\n`,
                `\\${escapedImage}\n\n`,
                `${entityVideo.replace("<", "&lt;").replace(">", "&gt;")}\n\n`,
                "第二段已到达。\n\n",
              ].join(""),
              beforeGate: "html",
            },
            {
              text: [
                "第三段已到达。\n\n",
                `![远程插图](${external}/image.png)\n\n`,
                `![插图 [说明](${external}/caption)](${external}/labeled.png)\n\n`,
                `[**![状态徽章](${external}/badge.png)**](${external}/status)\n\n`,
                "![同源插图](/should-not-load.png)\n\n",
                `[阅读资料](${external}/guide)\n\n`,
                "[无效协议](javascript:alert%281%29)",
              ].join(""),
              beforeGate: "links",
            },
          ],
          finishReason: "stop",
        },
      ],
    },
  });

  test("过滤原始 HTML，图片仅显示链接，外链在新标签页打开且样式符合 CSP", async ({
    context,
    page,
    fakeModel,
  }) => {
    const requests: string[] = [];
    page.on("request", (request) => {
      if (
        request.resourceType() === "image" ||
        request.url().startsWith(external)
      )
        requests.push(request.url());
    });
    const violations: string[] = [];
    await page.exposeFunction("recordReadingCspViolation", (value: string) => {
      violations.push(value);
    });
    // 在读取历史的真实页面中也检查动态样式与资源策略。
    await page.addInitScript(() => {
      document.addEventListener("securitypolicyviolation", (event) => {
        void (
          window as unknown as {
            recordReadingCspViolation: (value: string) => Promise<void>;
          }
        ).recordReadingCspViolation(event.effectiveDirective);
      });
    });
    await page.reload();
    await context.route(external + "/**", (route) =>
      route.fulfill({ body: "外部资料" }),
    );
    await page.getByRole("textbox", { name: "提问" }).fill("检查资源");
    await page.getByRole("button", { name: "发送" }).click();
    const pending = page.getByText("正在生成回答…");
    const answer = page.getByLabel("回答内容");
    const rawHTML = answer.locator(
      "script, img, iframe, video, audio, source, link, style, [onclick], [onerror], [src], [srcset], [style]",
    );
    await expect(answer.getByText("第一段已到达。")).toBeVisible();
    await expect(pending).toBeVisible();
    await expect(rawHTML).toHaveCount(0);

    await fakeModel.release("html");
    await expect(answer.getByText("第二段已到达。")).toBeVisible();
    await expect(pending).toBeVisible();
    await expect(rawHTML).toHaveCount(0);
    await expect(
      answer.getByRole("button", { name: "带事件的原始标签" }),
    ).toHaveCount(0);
    await expect(answer.getByText(escapedImage, { exact: true })).toBeVisible();
    await expect(answer.getByText(entityVideo, { exact: true })).toBeVisible();
    expect(requests).toEqual([]);

    await fakeModel.release("links");
    await expect(answer.getByText("第三段已到达。")).toBeVisible();
    await expect(pending).toBeHidden();
    await expect(
      answer.getByRole("link", { name: "远程插图" }),
    ).toHaveAttribute("href", external + "/image.png");
    await expect(answer.getByText("同源插图")).toBeVisible();
    await expect(rawHTML).toHaveCount(0);
    await expect(answer.getByText(escapedImage, { exact: true })).toBeVisible();
    await expect(answer.getByText(entityVideo, { exact: true })).toBeVisible();
    const labeledImage = answer.getByRole("link", { name: "插图 说明" });
    await expect(labeledImage).toHaveAttribute(
      "href",
      external + "/labeled.png",
    );
    await expect(answer.locator('a[href$="/caption"], a a')).toHaveCount(0);
    const badge = answer.getByRole("link", { name: "状态徽章" });
    await expect(badge).toHaveCount(1);
    await expect(badge).toHaveAttribute("href", external + "/status");
    await expect(answer.locator('a[href$="/badge.png"], a a')).toHaveCount(0);
    await expect(
      answer.getByRole("button", { name: "带事件的原始标签" }),
    ).toHaveCount(0);
    await expect(answer.getByRole("link", { name: "无效协议" })).toHaveCount(0);
    expect(
      await page.locator("body").getAttribute("data-answer-script"),
    ).toBeNull();
    expect(
      await page.locator("body").getAttribute("data-answer-click"),
    ).toBeNull();
    expect(
      await page.locator("body").getAttribute("data-answer-image"),
    ).toBeNull();
    expect(requests).toEqual([]);

    const link = answer.getByRole("link", { name: "阅读资料" });
    for (const click of ["left", "middle", "control"] as const) {
      const [popup] = await Promise.all([
        page.waitForEvent("popup"),
        link.click(
          click === "control" ? { modifiers: ["Control"] } : { button: click },
        ),
      ]);
      await expect(popup).toHaveURL(external + "/guide");
      expect(await popup.evaluate(() => window.opener)).toBeNull();
      await popup.close();
    }
    await page.evaluate(() => {
      document.addEventListener(
        "contextmenu",
        (event) => {
          document.documentElement.dataset.linkContextMenu = String(
            !event.defaultPrevented,
          );
        },
        { once: true },
      );
    });
    await link.click({ button: "right" });
    await expect(page.locator("html")).toHaveAttribute(
      "data-link-context-menu",
      "true",
    );
    const [badgePage] = await Promise.all([
      page.waitForEvent("popup"),
      badge.click(),
    ]);
    await expect(badgePage).toHaveURL(external + "/status");
    await expect(page).toHaveURL(/\/conversations\/[\da-f-]+$/);
    expect(violations).toEqual([]);
  });

  test.describe("桌面窗口", () => {
    // 从首次导航前就登录桌面会话，避免浏览器的在途续期响应覆盖登录 Cookie。
    test.use({ loginClient: "desktop" });

    test("桌面会话刷新后等待确认客户端，确认前拦截外链", async ({
      context,
      page,
      fakeModel,
    }) => {
      await page
        .getByRole("textbox", { name: "提问" })
        .fill("生成用于回看的链接");
      await page.getByRole("button", { name: "发送" }).click();
      await fakeModel.release("html");
      await fakeModel.release("links");
      const link = page.getByRole("link", { name: "阅读资料" });
      await expect(link).toBeVisible();
      await expect(page.getByText("正在生成回答…")).toBeHidden();

      let allowClient = () => {};
      const waiting = new Promise<void>((resolve) => (allowClient = resolve));
      const themePath = "**/api/shell/theme-preference";
      await page.route(themePath, async (route) => {
        await waiting;
        await route.continue();
      });
      const opens: { method: string; body: unknown }[] = [];
      await page.route("**/api/desktop/open-external", async (route) => {
        opens.push({
          method: route.request().method(),
          body: route.request().postDataJSON(),
        });
        await route.fulfill({ json: { code: 200, message: "OK", data: null } });
      });
      const clientRequest = page.waitForRequest(themePath);
      await page.reload({ waitUntil: "domcontentloaded" });
      try {
        await clientRequest;
        await link.click();
        await expect(page.getByRole("alert")).toContainText(
          "尚未确认客户端类型",
        );
        expect(context.pages()).toHaveLength(1);
        expect(opens).toEqual([]);
        const confirmed = page.waitForResponse(themePath);
        allowClient();
        const theme = await confirmed;
        expect(theme.ok()).toBe(true);
        const { data }: { data: GetThemePreferenceResponseJson } =
          await theme.json();
        expect(data.client).toBe("CLIENT_KIND_DESKTOP");
        // 导航出现表示外壳已提交确认结果，链接在同一提交中收到客户端类型。
        await expect(
          page
            .getByRole("navigation", { name: "工作台导航" })
            .getByRole("link", { name: "会话", exact: true }),
        ).toBeVisible();
        await link.click();
        await expect
          .poll(() => opens)
          .toEqual([{ method: "POST", body: { url: external + "/guide" } }]);
        expect(context.pages()).toHaveLength(1);
      } finally {
        allowClient();
      }
    });
  });
});

test.describe("长回答阅读", () => {
  test.use({
    modelScript: {
      responses: [
        {
          chunks: [
            { text: "开头\n\n" + "先阅读这部分内容。\n\n".repeat(45) },
            { text: "新增段落\n\n", beforeGate: "scrolled-away" },
            {
              text: "末尾\n\n" + "接下来的内容。\n\n".repeat(20),
              beforeGate: "following",
            },
          ],
          finishReason: "stop",
        },
        { chunks: [{ text: "下一轮回答" }], finishReason: "stop" },
      ],
    },
  });

  test("离开底部时保留阅读位置，提示新内容，返回底部后恢复跟随", async ({
    page,
    fakeModel,
  }) => {
    // 在真实 SSE 到达时先改变 scrollTop，延后滚动通知以固定复现顺序。
    await page.addInitScript(() => {
      window.EventSource = new Proxy(window.EventSource, {
        construct(Target, args: ConstructorParameters<typeof EventSource>) {
          const stream = new Target(...args);
          stream.addEventListener(
            "item_delta",
            (event: MessageEvent<string>) => {
              if (!event.data.includes("新增段落")) return;
              const viewport =
                document.querySelector<HTMLElement>('[role="log"]');
              if (!viewport) throw new Error("找不到会话内容区域");
              viewport.addEventListener(
                "scroll",
                (scroll) => scroll.stopImmediatePropagation(),
                {
                  capture: true,
                  once: true,
                },
              );
              viewport.scrollTop = 0;
            },
          );
          return stream;
        },
      });
    });
    await page.reload();
    const viewport = page.getByRole("log", { name: "会话内容" });
    const bottomGap = () =>
      viewport.evaluate(
        (element) =>
          element.scrollHeight - element.clientHeight - element.scrollTop,
      );
    await page.getByRole("textbox", { name: "提问" }).fill("请给出长回答");
    await page.getByRole("button", { name: "发送" }).click();
    const answer = page.getByLabel("回答内容");
    await expect(answer.getByText("先阅读这部分内容。").last()).toBeVisible();
    await expect.poll(bottomGap).toBeLessThanOrEqual(2);

    const notice = page.getByRole("button", { name: "查看新内容" });
    await expect(notice).toBeHidden();
    await fakeModel.release("scrolled-away");
    await expect(answer.getByText("新增段落")).toBeVisible();
    await expect(notice).toBeVisible();
    await expect(answer.getByText("开头", { exact: true })).toBeInViewport();
    expect(await viewport.evaluate((element) => element.scrollTop)).toBe(0);

    await notice.click();
    await expect(notice).toBeHidden();
    await expect.poll(bottomGap).toBeLessThanOrEqual(2);
    await fakeModel.release("following");
    await expect(answer.getByText("末尾", { exact: true })).toBeVisible();
    await expect(page.getByText("正在生成回答…")).toBeHidden();
    await expect.poll(bottomGap).toBeLessThanOrEqual(2);
    await expect(notice).toBeHidden();
  });

  test("离开底部提交时，输入区立即显示反馈并保留阅读位置", async ({
    page,
    fakeModel,
  }) => {
    const input = page.getByRole("textbox", { name: "提问" });
    const send = page.getByRole("button", { name: "发送" });
    await input.fill("请给出长回答");
    await send.click();
    await fakeModel.release("scrolled-away");
    await fakeModel.release("following");
    const viewport = page.getByRole("log", { name: "会话内容" });
    const opening = page.getByText("开头", { exact: true });
    // 提问响应和 SSE 独立到达，占位隐藏时长回答可能还未显示。
    await expect(
      viewport.getByLabel("回答内容").getByText("末尾", { exact: true }),
    ).toBeVisible();
    await expect(page.getByText("正在生成回答…")).toBeHidden();
    await expect
      .poll(() =>
        viewport.evaluate(({ scrollHeight, clientHeight, scrollTop }) => ({
          canScroll: scrollHeight > clientHeight,
          atBottom: scrollHeight - clientHeight - scrollTop <= 2,
        })),
      )
      .toEqual({ canScroll: true, atBottom: true });
    await viewport.evaluate((element) => (element.scrollTop = 0));
    await expect(opening).toBeInViewport();

    let allowAsk = () => {};
    const waiting = new Promise<void>((resolve) => (allowAsk = resolve));
    const requested = page.waitForRequest("**/api/conversations/*/ask");
    await page.route("**/api/conversations/*/ask", async (route) => {
      await waiting;
      await route.continue();
    });
    await input.fill("继续提问");
    try {
      await send.click();
      await requested;
      await expect(
        page.getByRole("status").filter({ hasText: "正在提交提问…" }),
      ).toBeInViewport();
      expect(await viewport.evaluate((element) => element.scrollTop)).toBe(0);
      await expect(opening).toBeInViewport();
    } finally {
      allowAsk();
    }
    await expect(page.getByText("下一轮回答")).toHaveCount(1);
  });
});

test.describe("分段流式渲染", () => {
  const sections = Array.from({ length: 24 }, (_, index) => ({
    title: `第 ${index + 1} 节`,
    gate: `section-${index + 1}`,
    body: `这一节的序号为 ${index + 1}。核对每段文字和格式后再继续读取下一节。`.repeat(
      36,
    ),
  }));
  test.use({
    modelScript: {
      responses: [
        {
          chunks: sections.flatMap(({ title, gate, body }) => [
            { text: `## ${title}\n\n`, beforeGate: gate },
            ...(body.match(/.{1,48}/g) ?? []).map((text) => ({ text })),
            { text: "\n\n" },
          ]),
          finishReason: "stop",
        },
      ],
    },
  });

  test("逐节接收长回答并保持已渲染的章节可读", async ({ page, fakeModel }) => {
    await page.getByRole("textbox", { name: "提问" }).fill("请分节回答");
    await page.getByRole("button", { name: "发送" }).click();
    const answer = page.getByLabel("回答内容");
    const first = sections[0];
    for (const { title, gate, body } of sections) {
      await fakeModel.release(gate);
      await expect(
        answer.getByRole("heading", { name: title, exact: true }),
      ).toBeVisible();
      await expect(answer.getByText(body, { exact: true })).toBeVisible();
      await expect(answer.getByText(first.body, { exact: true })).toBeVisible();
    }
    await expect(page.getByText("正在生成回答…")).toBeHidden();
    await expect(answer.getByRole("heading")).toHaveText(
      sections.map(({ title }) => title),
    );
    await expect(answer.locator("p")).toHaveText(
      sections.map(({ body }) => body),
    );
  });
});

test.describe("并行会话", () => {
  test.use({
    modelScript: {
      responses: [
        {
          chunks: [
            { text: "甲会话首段" },
            { text: "，甲会话末段", beforeGate: "first-answer" },
          ],
          finishReason: "stop",
        },
        {
          chunks: [
            { text: "乙会话首段" },
            { text: "，乙会话末段", beforeGate: "second-answer" },
          ],
          finishReason: "stop",
        },
      ],
    },
  });

  test("切换会话可继续提问，两条运行独立完成", async ({ page, fakeModel }) => {
    const first = new URL(page.url()).pathname;
    const input = page.getByRole("textbox", { name: "提问" });
    const send = page.getByRole("button", { name: "发送" });
    const answer = page.getByLabel("回答内容");
    const pending = page.getByText("正在生成回答…");
    await input.fill("甲会话提问");
    await send.click();
    await expect(answer).toHaveText("甲会话首段");
    await expect(pending).toBeVisible();

    const second = await newConversation(page);
    expect(second).not.toBe(first);
    await input.fill("乙会话提问");
    await send.click();
    await expect(answer).toHaveText("乙会话首段");
    await expect(pending).toBeVisible();

    const list = page.getByRole("navigation", { name: "会话列表" });
    await list.locator(`a[href="${first}"]`).click();
    await expect(pending).toBeVisible();
    await fakeModel.release("first-answer");
    await expect(answer).toHaveText("甲会话首段，甲会话末段");
    await expect(pending).toBeHidden();

    await list.locator(`a[href="${second}"]`).click();
    await expect(pending).toBeVisible();
    await fakeModel.release("second-answer");
    await expect(answer).toHaveText("乙会话首段，乙会话末段");
    await expect(pending).toBeHidden();
  });
});
