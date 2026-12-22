import { expect } from "@playwright/test";
import { test } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

test.use({
  consoleOptions: { environment: () => ({ QISHENG_E2E_SETTINGS: "1" }) },
});

const probeAssets = /\/plugins\/settings[az]\/assets\//;
const errorMessage = "无法打开此设置分区。请检查插件状态后重试。";

test("主题刷新失败和恢复期间保留分区草稿与导航，收到 401 后要求登录", async ({
  page,
}) => {
  const token = await issueLoginToken(page.request);
  await page.goto(`/settings#login=${token}`);
  const navigation = page.getByRole("link", { name: "插件", exact: true });
  const general = page.getByRole("region", { name: "测试常规设置" });
  const draft = general.getByRole("textbox", { name: "分区草稿" });
  const themeError = page.getByText("无法读取主题设置。");
  await expect(navigation).toBeVisible();
  await draft.fill("待保存的设置");

  let status = 503;
  await page.route("**/api/shell/theme-preference", (route) =>
    status === 200
      ? route.continue()
      : route.fulfill({ status, json: { message: "测试主题接口故障" } }),
  );
  const reconnect = () =>
    page.evaluate(() => {
      window.dispatchEvent(new Event("offline"));
      window.dispatchEvent(new Event("online"));
    });

  await reconnect();
  await expect(themeError).toBeVisible({ timeout: 15_000 });
  await expect(navigation).toBeVisible();
  await expect(draft).toHaveValue("待保存的设置");
  await general.getByRole("button", { name: "计数 0" }).click();

  status = 200;
  await reconnect();
  await expect(themeError).toBeHidden();
  await expect(navigation).toBeVisible();
  await expect(draft).toHaveValue("待保存的设置");
  await expect(general.getByRole("button", { name: "计数 1" })).toBeVisible();

  status = 401;
  await reconnect();
  await expect(page.getByRole("status")).toContainText("qisheng open");
  await expect(navigation).toBeHidden();
  await expect(general).toBeHidden();
});

test("渲染使用 React.memo 包装的设置分区导出", async ({ page }) => {
  const token = await issueLoginToken(page.request);
  await page.goto(`/settings#login=${token}`);
  const wrapped = page.getByRole("region", { name: "第二个插件的设置" });
  await wrapped
    .getByRole("button", { name: "计数 0" })
    .click({ timeout: 5000 });
  await expect(wrapped.getByRole("button", { name: "计数 1" })).toBeVisible();
});

test("进入设置页才加载插件，按清单渲染分区并隔离渲染失败", async ({ page }) => {
  const requests: string[] = [];
  page.on("request", (request) => {
    if (probeAssets.test(request.url())) requests.push(request.url());
  });
  await page.addInitScript(() => {
    window.cspViolations = [];
    document.addEventListener(
      "securitypolicyviolation",
      ({ effectiveDirective, blockedURI }) => {
        window.cspViolations.push({
          directive: effectiveDirective,
          blockedURI,
        });
      },
    );
  });
  const token = await issueLoginToken(page.request);
  await page.goto(`/#login=${token}`);
  await expect(
    page.getByRole("link", { name: "插件", exact: true }),
  ).toBeVisible();
  expect(requests).toEqual([]);

  await page.getByRole("link", { name: "设置", exact: true }).click();
  await expect(page.getByRole("heading", { level: 2 })).toHaveText([
    "主题",
    "智能体",
    "网络",
    "网页搜索（Exa）",
    "MCP 服务",
    "模型服务",
    "测试常规设置",
    "测试故障设置",
    "测试缺失导出",
    "第二个插件的设置",
    "工具与审批",
  ]);
  const general = page.getByRole("region", { name: "测试常规设置" });
  const failing = page.getByRole("region", { name: "测试故障设置" });
  const missing = page.getByRole("region", { name: "测试缺失导出" });
  const second = page.getByRole("region", { name: "第二个插件的设置" });
  await expect(general.getByText("运行中")).toBeVisible();
  await expect(second.getByRole("button", { name: "计数 0" })).toBeVisible();
  await expect(missing.getByRole("alert")).toHaveText(errorMessage);
  expect(requests).toHaveLength(2);

  await general.getByRole("button", { name: "计数 0" }).click();
  await failing.getByRole("button", { name: "触发渲染故障" }).click();
  await expect(failing.getByRole("alert")).toHaveText(errorMessage);
  await expect(general.getByRole("button", { name: "计数 1" })).toBeVisible();
  await second.getByRole("button", { name: "计数 0" }).click();
  await expect(second.getByRole("button", { name: "计数 1" })).toBeVisible();
  await page.getByText("深色", { exact: true }).click();
  await expect(page.getByRole("radio", { name: "深色" })).toBeChecked();
  await expect(page.getByRole("main")).toHaveCSS("color-scheme", "dark");

  await failing.getByRole("button", { name: "重试分区" }).click();
  await expect(
    failing.getByRole("button", { name: "触发渲染故障" }),
  ).toBeVisible();
  await expect(general.getByRole("button", { name: "计数 1" })).toBeVisible();
  await expect(second.getByRole("button", { name: "计数 1" })).toBeVisible();
  await expect(page.getByRole("radio", { name: "深色" })).toBeChecked();
  expect(requests).toHaveLength(2);
  expect(await page.evaluate(() => window.cspViolations)).toEqual([]);
});

test("分区请求失败后可以在原卡片重试", async ({ page }) => {
  const token = await issueLoginToken(page.request);
  await page.route(/\/plugins\/settingsz\/assets\//, (route) => route.abort(), {
    times: 1,
  });
  await page.goto(`/settings#login=${token}`);
  const second = page.getByRole("region", { name: "第二个插件的设置" });
  const general = page.getByRole("region", { name: "测试常规设置" });
  await expect(second.getByRole("alert")).toHaveText(errorMessage);
  await general.getByRole("button", { name: "计数 0" }).click();
  await second.getByRole("button", { name: "重试分区" }).click();
  await expect(second.getByRole("button", { name: "计数 0" })).toBeVisible();
  await expect(general.getByRole("button", { name: "计数 1" })).toBeVisible();
});

test("未登录可见外壳登录提示，分区和插件资源仍受登录保护", async ({ page }) => {
  const requests: string[] = [];
  page.on("request", (request) => {
    if (probeAssets.test(request.url())) requests.push(request.url());
  });
  const response = await page.goto("/settings");
  expect(response?.status()).toBe(200);
  await expect(page.getByRole("status")).toContainText("qisheng open");
  await expect(page.getByRole("radio", { name: "跟随系统" })).toBeDisabled();
  await expect(page.getByRole("heading", { level: 2 })).toHaveText(["主题"]);
  expect(requests).toEqual([]);

  const html = await response?.text();
  const entry = html?.match(/\/plugins\/settingsa\/assets\/[\w-]+\.js/)?.[0];
  if (!entry) throw new Error("设置页缺少测试插件入口");
  expect((await page.request.get(entry)).status()).toBe(401);
});
