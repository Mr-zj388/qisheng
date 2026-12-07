import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { expect, type Page } from "@playwright/test";
import { test, withConsole } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

const pluginIDs = [
  "server",
  "storage",
  "auth",
  "secrets",
  "shell",
  "system",
  "egress",
  "models",
  "llmapi",
  "agents",
  "projects",
  "conversations",
];
const systemAsset = "/plugins/system/assets/";
const pluginsPath = "/system/plugins";
const systemAPI = "/api/system/plugins";

async function loginAndWaitForSystem(page: Page) {
  const token = await issueLoginToken(page.request);
  const response = await page.goto(`/#login=${token}`);
  await expect(
    page.getByRole("link", { name: "插件", exact: true }),
  ).toHaveAttribute("href", pluginsPath);
  // 导航来自清单，出现时 system 的隧道路由可能还在等待插件启动。
  await expect
    .poll(
      async () => {
        const result = await page.request.get(systemAPI);
        const status = result.status();
        await result.dispose();
        return status;
      },
      { message: "等待 system 插件提供接口" },
    )
    .toBe(200);
  return response;
}

test("登录后按需加载插件包，共享 React，并展示组合中的插件和依赖", async ({
  page,
}) => {
  expect((await page.request.get(systemAPI)).status()).toBe(401);
  const requests: string[] = [];
  const browserErrors: string[] = [];
  page.on("request", (request) => {
    if (request.resourceType() === "script")
      requests.push(new URL(request.url()).pathname);
  });
  page.on("pageerror", (error) => browserErrors.push(error.message));
  await page.addInitScript(() => {
    document.addEventListener(
      "securitypolicyviolation",
      ({ effectiveDirective, blockedURI }) => {
        document.documentElement.setAttribute(
          "data-csp-violation",
          effectiveDirective + " " + blockedURI,
        );
      },
    );
  });

  const homeResponse = await loginAndWaitForSystem(page);
  expect(requests.filter((path) => path.startsWith(systemAsset))).toEqual([]);
  const nonce = await page
    .locator('meta[property="csp-nonce"]')
    .evaluate((meta: HTMLMetaElement) => meta.nonce);
  expect(nonce).toBeTruthy();
  expect(homeResponse?.headers()["content-security-policy"]).toContain(
    `'nonce-${nonce}'`,
  );
  const map = page.locator('script[type="importmap"]');
  expect(await map.evaluate((script: HTMLScriptElement) => script.nonce)).toBe(
    nonce,
  );
  const imports: Record<string, string> = JSON.parse(
    (await map.textContent()) ?? "{}",
  ).imports;
  for (const name of [
    "react",
    "react-dom",
    "react-router",
    "@tanstack/react-query",
    "antd",
    "@ant-design/icons",
    "@bufbuild/protobuf",
    "@qisheng/ui-sdk",
  ]) {
    expect(imports[name]).toMatch(/^\/plugins\/shell\/assets\/.+-[\w-]+\.js$/);
  }
  const entry = imports["@qisheng/plugin-system"];
  expect(entry).toMatch(/^\/plugins\/system\/assets\/index-[\w-]+\.js$/);
  expect((await page.request.get("/api/server/status")).status()).toBe(401);

  await expect(
    page.getByRole("heading", { name: "会话", exact: true }),
  ).toBeVisible();
  const wrappers = new Set(Object.values(imports));
  const runtime = /^\/plugins\/shell\/assets\/react-[\w-]{8}\.js$/;
  const initialReact = requests.filter(
    (path) => runtime.test(path) && !wrappers.has(path),
  );
  expect(initialReact).toHaveLength(1);

  const fetched = page.waitForResponse(
    (response) => new URL(response.url()).pathname === entry,
  );
  await page.getByRole("link", { name: "插件", exact: true }).click();
  const asset = await fetched;
  expect(asset.status()).toBe(200);
  expect(asset.headers()["cache-control"]).toBe(
    "public, max-age=31536000, immutable",
  );
  await expect(page).toHaveURL(/\/system\/plugins$/);
  await expect(
    page.getByRole("heading", { name: "插件", exact: true }),
  ).toBeVisible();
  const table = page.getByRole("table");
  await expect(table.locator("tbody").getByRole("row")).toHaveCount(
    pluginIDs.length,
  );
  for (const id of pluginIDs) {
    const row = table.getByRole("row").filter({
      has: page
        .getByText(id, { exact: true })
        .and(page.locator("td:first-child code")),
    });
    await expect(
      row.getByRole("cell", { name: "运行中", exact: true }),
    ).toBeVisible();
  }
  const systemRow = table
    .getByRole("row")
    .filter({ hasText: "查看插件的状态、依赖和状态变化记录" });
  await expect(systemRow.getByText("kernel.v1.PluginService")).toBeVisible();
  await expect(systemRow.getByText("kernel · 必需")).toBeVisible();
  // 插件使用 React 的 useId，并消费外壳提供的 QueryClient。
  // 页面能渲染和取数，且导航没有请求额外的 React 运行时。
  expect(
    requests.filter((path) => runtime.test(path) && !wrappers.has(path)),
  ).toEqual(initialReact);
  expect(requests.filter((path) => path.startsWith(systemAsset))).toEqual([
    entry,
  ]);
  expect(browserErrors).toEqual([]);
  await expect(page.locator("html")).not.toHaveAttribute("data-csp-violation");

  expect((await page.reload())?.status()).toBe(200);
  await expect(
    page.getByRole("heading", { name: "插件", exact: true }),
  ).toBeVisible();
  await expect(
    table.getByText("kernel.v1.PluginService").first(),
  ).toBeVisible();
  await expect(page.locator("html")).not.toHaveAttribute("data-csp-violation");
});

test("非关键插件失败时显示真实失败原因和状态变化时间", async ({ browser }) => {
  const invalidField = "e2eUnknownSetting";
  await withConsole(
    async ({ url }) => {
      const page = await browser.newPage({ baseURL: url });
      try {
        await loginAndWaitForSystem(page);
        await page.getByRole("link", { name: "插件", exact: true }).click();
        const failed = page.getByRole("row").filter({
          has: page
            .locator("td:first-child code")
            .and(page.getByText("secrets", { exact: true })),
        });
        await expect(
          failed.getByRole("cell", { name: "失败", exact: true }),
        ).toBeVisible();
        await expect(
          failed
            .getByText(invalidField, { exact: false })
            .filter({ visible: true }),
        ).toBeVisible();
        await failed.getByText("状态记录", { exact: true }).click();
        const change = failed
          .getByRole("listitem")
          .filter({ hasText: invalidField });
        await expect(change.getByText("失败", { exact: true })).toBeVisible();
        const time = change.locator("time");
        await expect(time).toBeVisible();
        await expect(time).toHaveAttribute(
          "datetime",
          /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$/,
        );
      } finally {
        await page.close();
      }
    },
    { config: `plugins:\n  secrets:\n    ${invalidField}: true\n` },
  );
});

test("非关键插件运行故障后自动重启，并在插件页保留失败原因", async ({
  browser,
}) => {
  const triggerName = "e2e-secrets-failure";
  await withConsole(
    async ({ url, dataDir }) => {
      const page = await browser.newPage({ baseURL: url });
      try {
        await loginAndWaitForSystem(page);
        await page.getByRole("link", { name: "插件", exact: true }).click();
        const row = page.getByRole("row").filter({
          has: page
            .locator("td:first-child code")
            .and(page.getByText("secrets", { exact: true })),
        });
        const running = row.getByRole("cell", { name: "运行中", exact: true });
        await expect(running).toBeVisible();
        await row.getByText("状态记录", { exact: true }).click();
        await writeFile(join(dataDir, triggerName), "", { flag: "wx" });

        const failure = row.getByRole("listitem").filter({
          hasText: "测试密钥插件运行故障",
        });
        await expect(failure.getByText("失败", { exact: true })).toBeVisible();
        await expect(failure.locator("time")).toBeVisible();
        await expect(
          row.getByRole("listitem").filter({
            hasText: "上次失败后退避 1s，自动重启",
          }),
        ).toBeVisible();
        await expect(running).toBeVisible();
        expect((await page.request.get("/readyz")).status()).toBe(200);
      } finally {
        await page.close();
      }
    },
    {
      environment: (dataDir) => ({
        QISHENG_E2E_SECRETS_FAILURE_FILE: join(dataDir, triggerName),
      }),
    },
  );
});
