import { expect } from "@playwright/test";
import { test, withConsole } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

const environment = () => ({ QISHENG_E2E_TEST_PAGES: "1" });
const itemPath = "/testplugin/items/42";
const newItemPath = "/testplugin/items/new";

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
  // 首页路由在插件入口加载完成后才提交。继续前还要等会话列表可操作。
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

test("登录后打开首页跳转到已声明的固定页面", async ({ browser }) => {
  await withConsole(
    async ({ url }) => {
      const page = await browser.newPage({ baseURL: url });
      try {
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
