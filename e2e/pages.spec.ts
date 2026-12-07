import { expect } from "@playwright/test";
import { test, throttlePage, withConsole } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

const environment = () => ({ QISHENG_E2E_TEST_PAGES: "1" });
const itemPath = "/testplugin/items/42";
const newItemPath = "/testplugin/items/new";
const pluginStarting = {
  status: 503,
  json: {
    code: 503,
    message: "插件暂不可用",
    errorCode: "SERVICE_UNAVAILABLE",
    data: null,
  },
};

test.use({ consoleOptions: { environment } });

test("首次直达参数页面和刷新都可读取参数，固定路径优先匹配", async ({
  page,
}) => {
  const requests: string[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (path.startsWith("/plugins/testplugin/assets/")) requests.push(path);
  });
  const token = await issueLoginToken(page.request);
  await page.goto(`/#login=${token}`);
  await expect(
    page.getByRole("link", { name: "插件", exact: true }),
  ).toBeVisible();
  // 首页先提交路由和标题，继续前还要等会话列表可操作。
  await page.waitForURL("/conversations");
  await expect(page.getByRole("heading", { name: "会话" })).toBeVisible();
  await expect(page.getByRole("button", { name: "新建会话" })).toBeEnabled();
  expect(requests).toEqual([]);

  expect((await page.goto(itemPath))?.status()).toBe(200);
  await expect(
    page.getByRole("heading", { name: "测试条目 42" }),
  ).toBeVisible();
  expect(requests).toHaveLength(1);
  expect((await page.reload())?.status()).toBe(200);
  await expect(
    page.getByRole("heading", { name: "测试条目 42" }),
  ).toBeVisible();

  await page.getByRole("link", { name: "新建测试条目" }).click();
  await expect(page).toHaveURL(new RegExp(`${newItemPath}$`));
  await expect(
    page.getByRole("heading", { name: "新建测试条目" }),
  ).toBeVisible();

  await page.goto("/testplugin/%69tems/hello%20world/");
  await expect(
    page.getByRole("heading", { name: "测试条目 hello world" }),
  ).toBeVisible();
});

test.describe("会话插件晚就绪", () => {
  test.use({ cpuRate: 4 });

  test("会话入口启动较晚时显示标题并自动恢复页面", async ({ page }) => {
    let ready = false;
    let rejected = 0;
    await page.route(
      /\/plugins\/conversations\/assets\/index-[^/]+\.js(?:\?|$)/,
      async (route) => {
        if (ready) return route.continue();
        rejected++;
        await route.fulfill(pluginStarting);
      },
    );
    const token = await issueLoginToken(page.request);
    await page.goto(`/#login=${token}`);
    await page.waitForURL("/conversations");
    await expect(
      page.getByRole("heading", { name: "会话", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("status").filter({ hasText: "正在加载插件页面" }),
    ).toBeVisible();
    // 至少让最初的入口导入和一次就绪探测都失败，标题仍然可见。
    await expect.poll(() => rejected).toBeGreaterThanOrEqual(2);
    ready = true;
    await expect(
      page.getByRole("navigation", { name: "会话列表" }),
    ).toBeVisible();
    await expect(page.getByRole("button", { name: "新建会话" })).toBeEnabled();
    await expect(page.getByRole("textbox", { name: "提问" })).toBeVisible();
  });

  test("会话接口启动较晚时保留页面框架并自动恢复操作", async ({ page }) => {
    let listReady = false;
    let listAttempts = 0;
    let detailReady = false;
    const listRoute = /\/api\/conversations(?:\?|$)/;
    await page.route(listRoute, async (route) => {
      if (listReady) return route.continue();
      listAttempts++;
      await route.fulfill(pluginStarting);
    });
    await page.route(/\/api\/conversations\/[\da-f-]+$/, (route) =>
      detailReady ? route.continue() : route.fulfill(pluginStarting),
    );
    const token = await issueLoginToken(page.request);
    await page.goto(`/#login=${token}`);
    await page.waitForURL("/conversations");
    const heading = page.getByRole("heading", { name: "会话", exact: true });
    const list = page.getByRole("navigation", { name: "会话列表" });
    const create = page.getByRole("button", { name: "新建会话" });
    const input = page.getByRole("textbox", { name: "提问" });
    const starting = page
      .getByRole("status")
      .filter({ hasText: "正在等待会话服务启动" });
    await expect(heading).toBeVisible();
    await expect(list).toBeVisible();
    await expect(create).toBeDisabled();
    await expect(input).toBeVisible();
    await expect(starting).toBeVisible();
    // 直接观察第四次 503，保留可区分快速重试和默认指数退避的时间窗口。
    if (listAttempts < 4) {
      await page.waitForResponse(
        (response) =>
          listRoute.test(response.url()) &&
          response.status() === pluginStarting.status &&
          listAttempts >= 4,
        { timeout: 3500 },
      );
    }
    listReady = true;
    await expect(create).toBeEnabled();
    await create.click();
    await page.waitForURL(/\/conversations\/[\da-f-]+$/);
    await expect(list.getByRole("link")).toHaveCount(1);
    await expect(heading).toBeVisible();
    await expect(input).toBeVisible();
    await expect(input).toBeDisabled();
    await expect(starting).toBeVisible();
    detailReady = true;
    await expect(input).toBeEnabled();
    await expect(starting).toBeHidden();
  });
});

test("登录后打开首页跳转到已声明的固定页面", async ({ browser }) => {
  await withConsole(
    async ({ url }) => {
      const page = await browser.newPage({ baseURL: url });
      try {
        await throttlePage(page);
        await page.goto("/");
        await expect(page.getByText("请运行", { exact: false })).toBeVisible();
        await expect(page).toHaveURL(`${url}/`);

        const token = await issueLoginToken(page.request);
        // 使用一次完整页面加载，模拟从命令行或桌面窗口打开登录地址。
        await page.goto("about:blank");
        await page.goto(`/#login=${token}`);
        await expect(page).toHaveURL(`${url}${newItemPath}`);
        const heading = page.getByRole("heading", { name: "新建测试条目" });
        await expect(heading).toBeVisible();

        await page.getByRole("link", { name: "设置" }).click();
        await page.getByRole("link", { name: "工作台" }).click();
        await expect(page).toHaveURL(`${url}${newItemPath}`);
        await expect(heading).toBeVisible();
        await page.goBack();
        await expect(page).toHaveURL(`${url}/settings`);
      } finally {
        await page.close();
      }
    },
    {
      environment,
      config: `plugins:\n  shell:\n    homeRoute: ${newItemPath}\n`,
    },
  );
});
