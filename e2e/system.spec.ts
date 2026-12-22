import { writeFileSync } from "node:fs";
import { unlink, writeFile } from "node:fs/promises";
import { join } from "node:path";
import {
  expect,
  type APIResponse,
  type Page,
  type Response,
} from "@playwright/test";
import type { LoginResponseJson } from "../gen/ts/proto/common/v1/login_token_pb";
import type { ListPluginsResponseJson } from "../gen/ts/proto/system/v1/plugins_pb";
import { test, waitForPluginReady, withConsole } from "./console.fixture";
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
  "tools",
  "web",
  "exa",
  "mcp",
  "agents",
  "projects",
  "conversations",
];
const systemAsset = "/plugins/system/assets/";
const pluginsPath = "/system/plugins";
const systemAPI = "/api/system/plugins";
// 96 DPI 下 1200×800 外框的内容区为 1184×761。无头 Chromium 隐藏滚动条，预扣 17 px 再留余量。
const desktopViewport = { width: 1160, height: 760 };

function pluginRow(page: Page, id: string) {
  return page
    .getByRole("table")
    .getByRole("row")
    .filter({
      has: page
        .getByText(id, { exact: true })
        .and(page.locator("td:first-child code")),
    });
}

// 通过快照固定运行中插件的 PID，避免列宽随实际进程号变化。
async function mockRunningProcess(page: Page, pluginID: string, pid: number) {
  await page.route(`**${systemAPI}`, async (route) => {
    const response = await route.fetch();
    const body: { data: ListPluginsResponseJson } = await response.json();
    const plugin = body.data.plugins?.find(({ id }) => id === pluginID);
    if (!plugin) throw new Error(`插件快照缺少 ${pluginID}`);
    plugin.executionMode = "EXECUTION_MODE_OUT_OF_PROCESS";
    plugin.pid = pid;
    await route.fulfill({ response, json: body });
  });
}

async function watchBrowserErrors(page: Page, expectedDeniedPath?: string) {
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("console", (message) => {
    if (message.type() !== "error") return;
    if (
      expectedDeniedPath &&
      message.location().url.endsWith(expectedDeniedPath) &&
      /Failed to load resource:.*403/.test(message.text())
    )
      return;
    errors.push(message.text());
  });
  await page.addInitScript(() => {
    document.addEventListener(
      "securitypolicyviolation",
      ({ effectiveDirective, blockedURI }) => {
        document.documentElement.setAttribute(
          "data-csp-violation",
          `${effectiveDirective} ${blockedURI}`,
        );
      },
    );
  });
  return async () => {
    expect(errors).toEqual([]);
    await expect(page.locator("html")).not.toHaveAttribute(
      "data-csp-violation",
    );
  };
}

async function loginAndWaitForSystem(page: Page) {
  const token = await issueLoginToken(page.request);
  const response = await page.goto(`/#login=${token}`);
  await expect(
    page.getByRole("link", { name: "插件", exact: true }),
  ).toHaveAttribute("href", pluginsPath);
  // 导航来自清单，出现时 system 的隧道路由可能还在等待插件启动。
  await waitForPluginReady(page.request, systemAPI);
  return response;
}

async function loginControlToken(response: Response | APIResponse | null) {
  if (!response?.ok()) throw new Error("未成功兑换登录令牌");
  const { data }: { data: LoginResponseJson } = await response.json();
  if (!data.controlToken) throw new Error("登录响应未返回控制令牌");
  return data.controlToken;
}

async function openPluginPageWithFailure(page: Page) {
  const token = await issueLoginToken(page.request);
  // 先写入登录会话，再打开受保护的插件页。故障夹具中的会话插件也会等待依赖。
  const controlToken = await loginControlToken(
    await page.request.post("/login", { data: { token } }),
  );
  await waitForPluginReady(page.request, systemAPI);
  expect((await page.goto(pluginsPath))?.ok()).toBe(true);
  await page.evaluate(
    async ({ moduleName, controlToken }) => {
      const sdk: typeof import("../web/packages/ui-sdk/src/index") =
        await import(moduleName);
      sdk.writeControlToken(controlToken);
    },
    { moduleName: "@qisheng/ui-sdk", controlToken },
  );
}

test("登录后按需加载插件包，共享 React，并展示组合中的插件和依赖", async ({
  page,
}) => {
  expect((await page.request.get(systemAPI)).status()).toBe(401);
  const assertBrowserClean = await watchBrowserErrors(page);
  const requests: string[] = [];
  page.on("request", (request) => {
    if (request.resourceType() === "script")
      requests.push(new URL(request.url()).pathname);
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
    await expect(
      pluginRow(page, id).getByRole("cell", { name: "运行中", exact: true }),
    ).toBeVisible();
  }
  const systemRow = table
    .getByRole("row")
    .filter({ hasText: "查看插件的状态、依赖和状态变化记录" });
  for (const service of [
    "kernel.v1.PluginService",
    "kernel.v1.PluginControlService",
  ]) {
    const dependency = systemRow.getByRole("listitem").filter({
      has: page.getByText(service, { exact: true }),
    });
    await expect(dependency.getByText("kernel · 必需")).toBeVisible();
  }
  // 插件使用 React 的 useId，并消费外壳提供的 QueryClient。
  // 页面能渲染和取数，且导航没有请求额外的 React 运行时。
  expect(
    requests.filter((path) => runtime.test(path) && !wrappers.has(path)),
  ).toEqual(initialReact);
  expect(requests.filter((path) => path.startsWith(systemAsset))).toEqual([
    entry,
  ]);
  await assertBrowserClean();

  expect((await page.reload())?.status()).toBe(200);
  await expect(
    page.getByRole("heading", { name: "插件", exact: true }),
  ).toBeVisible();
  await expect(
    table.getByText("kernel.v1.PluginService").first(),
  ).toBeVisible();
  await assertBrowserClean();
});

test("非关键插件失败时显示真实失败原因和状态变化时间", async ({ browser }) => {
  const invalidField = "e2eUnknownSetting";
  await withConsole(
    async ({ url }) => {
      const page = await browser.newPage({
        baseURL: url,
        viewport: desktopViewport,
      });
      try {
        const assertBrowserClean = await watchBrowserErrors(page);
        await mockRunningProcess(page, "storage", 123456);
        await openPluginPageWithFailure(page);
        const failed = pluginRow(page, "secrets");
        await expect(
          failed.getByRole("cell", { name: "失败", exact: true }),
        ).toBeVisible();
        await expect(
          failed
            .getByText(invalidField, { exact: false })
            .filter({ visible: true }),
        ).toBeVisible();
        const list = page.getByRole("region", { name: "插件列表" });
        const history = failed.getByText("状态记录", { exact: true });
        const right = await list.evaluate((el) =>
          Math.min(el.getBoundingClientRect().right, window.innerWidth),
        );
        expect(
          await list.evaluate((el) => el.scrollWidth - el.clientWidth),
        ).toBe(0);
        for (const control of [
          pluginRow(page, "storage").getByText("进程外 PID 123456", {
            exact: true,
          }),
          failed.getByText("进程外", { exact: true }),
          history,
          failed.getByRole("switch"),
          failed.getByRole("button", { name: "重试", exact: true }),
        ]) {
          await expect(control).toBeVisible();
          expect(
            await control.evaluate((el) => el.getBoundingClientRect().right),
          ).toBeLessThanOrEqual(right);
        }
        await history.click();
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
        await assertBrowserClean();
      } finally {
        await page.close();
      }
    },
    {
      config: `plugins:\n  secrets:\n    mode: out_of_process\n    ${invalidField}: true\n`,
    },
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
        const assertBrowserClean = await watchBrowserErrors(page);
        await loginAndWaitForSystem(page);
        const stream = page.waitForResponse(
          (response) =>
            response.url().includes(`${systemAPI}/events?`) &&
            response.status() === 200,
        );
        await page.getByRole("link", { name: "插件", exact: true }).click();
        const row = pluginRow(page, "secrets");
        const running = row.getByRole("cell", { name: "运行中", exact: true });
        await expect(running).toBeVisible();
        expect((await stream).headers()["content-type"]).toContain(
          "text/event-stream",
        );
        await expect(row.getByText("进程内", { exact: true })).toBeVisible();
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
        await expect(
          row.getByRole("cell", { name: "1", exact: true }),
        ).toBeVisible();
        expect((await page.request.get("/readyz")).status()).toBe(200);
        await assertBrowserClean();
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

test("保护关键插件并在停用前展示必需下游，启用后恢复运行", async ({ page }) => {
  const assertBrowserClean = await watchBrowserErrors(page);
  await loginAndWaitForSystem(page);
  await page.getByRole("link", { name: "插件", exact: true }).click();

  const system = pluginRow(page, "system");
  await expect(system.getByRole("switch")).toBeDisabled();
  await expect(system.getByTitle("插件管理入口受保护，不能停用")).toBeVisible();
  const storage = pluginRow(page, "storage");
  await expect(storage.getByRole("switch")).toBeDisabled();
  await expect(storage.getByText("关键", { exact: true })).toBeVisible();

  const secrets = pluginRow(page, "secrets");
  const conversations = pluginRow(page, "conversations");
  await expect(
    conversations.getByRole("cell", { name: "运行中", exact: true }),
  ).toBeVisible();
  await secrets.getByRole("switch").click();
  const confirmation = page.getByRole("dialog", { name: /停用/ });
  await expect(
    confirmation.getByText(
      "重新启用后，仅未被单独停用且无自身故障的下游会自动恢复。",
    ),
  ).toBeVisible();
  await expect(
    confirmation.getByRole("listitem").filter({ hasText: "conversations" }),
  ).toBeVisible();
  await confirmation.getByRole("button", { name: "取消" }).click();
  await expect(secrets.getByRole("switch")).toBeChecked();

  await secrets.getByRole("switch").click();
  await confirmation.getByRole("button", { name: "确认停用" }).click();
  await expect(
    secrets.getByRole("cell", { name: "已停用", exact: true }),
  ).toBeVisible();
  await expect(
    conversations.getByRole("cell", { name: "等待依赖", exact: true }),
  ).toBeVisible();
  expect((await page.request.get("/readyz")).status()).toBe(200);
  await secrets.getByRole("switch").click();
  await expect(
    conversations.getByRole("cell", { name: "运行中", exact: true }),
  ).toBeVisible();
  await assertBrowserClean();
});

test("缺少控制令牌时拒绝停用预检并提示重新打开", async ({ page }) => {
  const previewPath = `${systemAPI}/llmapi/preview-disable`;
  const assertBrowserClean = await watchBrowserErrors(page, previewPath);
  const token = await issueLoginToken(page.request);
  expect((await page.request.post("/login", { data: { token } })).ok()).toBe(
    true,
  );
  await waitForPluginReady(page.request, systemAPI);
  expect((await page.goto(pluginsPath))?.ok()).toBe(true);
  const plugin = pluginRow(page, "llmapi");
  await expect(
    plugin.getByRole("cell", { name: "运行中", exact: true }),
  ).toBeVisible();

  const response = page.waitForResponse(
    (result) =>
      new URL(result.url()).pathname === previewPath &&
      result.request().method() === "POST",
  );
  await plugin.getByRole("switch").click();
  const denied = await response;
  expect(denied.status()).toBe(403);
  expect(await denied.json()).toMatchObject({
    errorCode: "CONTROL_TOKEN_REQUIRED",
  });
  const alert = plugin.getByRole("alert");
  await expect(alert).toContainText("qisheng open");
  await expect(alert).toContainText("重启桌面窗口");
  await expect(plugin.getByRole("switch")).toBeChecked();
  await assertBrowserClean();
});

test("SSE 断线后重新建立连接时读取最新快照", async ({ page }) => {
  const assertBrowserClean = await watchBrowserErrors(page);
  const login = page.waitForResponse(
    (response) =>
      new URL(response.url()).pathname === "/login" &&
      response.request().method() === "POST",
  );
  await loginAndWaitForSystem(page);
  const controlToken = await loginControlToken(await login);
  const headers = { "X-Qisheng-Control-Token": controlToken };
  let reconnectCursor: string | undefined;
  await page.route(`**${systemAPI}/events?*`, async (route) => {
    if (reconnectCursor !== undefined) {
      const url = new URL(route.request().url());
      // 用当前游标连接真实流，避免靠补发事件触发读快照。
      url.searchParams.set("after", reconnectCursor);
      await route.continue({ url: url.href });
      return;
    }
    expect(
      (
        await page.request.post(`${systemAPI}/llmapi/disable`, { headers })
      ).ok(),
    ).toBe(true);
    const snapshot = await page.request.get(systemAPI);
    reconnectCursor = (await snapshot.json()).data.lastSequence;
    await route.fulfill({
      contentType: "text/event-stream",
      body: "retry: 100\n\n",
    });
  });
  try {
    await page.getByRole("link", { name: "插件", exact: true }).click();
    await expect(
      pluginRow(page, "llmapi").getByRole("cell", {
        name: "已停用",
        exact: true,
      }),
    ).toBeVisible();
    await assertBrowserClean();
  } finally {
    if (reconnectCursor !== undefined) {
      expect(
        (
          await page.request.post(`${systemAPI}/llmapi/enable`, { headers })
        ).ok(),
      ).toBe(true);
    }
  }
});

test("依赖关系图高亮上下游并联动详情，时间线展开启动区间", async ({ page }) => {
  await page.setViewportSize(desktopViewport);
  const assertBrowserClean = await watchBrowserErrors(page);
  await loginAndWaitForSystem(page);
  await mockRunningProcess(page, "secrets", 9123);
  await page.getByRole("link", { name: "插件", exact: true }).click();
  await expect(
    pluginRow(page, "secrets").getByText("进程外 PID 9123", { exact: true }),
  ).toBeVisible();
  const list = page.getByRole("region", { name: "插件列表" });
  expect(await list.evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
  const graph = page.locator('svg[aria-label="插件依赖关系图"]');
  await expect(graph).toBeVisible();
  await expect(
    graph.getByRole("button", { name: "kernel", exact: true }),
  ).toBeVisible();
  const node = graph.getByRole("button", { name: "secrets", exact: true });
  await expect(
    node
      .getByText("进程外 · PID 9123", { exact: true })
      .filter({ visible: true }),
  ).toBeVisible();
  await node.click();
  await expect(node).toHaveAttribute("aria-pressed", "true");
  await expect(
    graph.locator('path[data-provider="storage"][data-consumer="secrets"]'),
  ).toHaveAttribute("data-highlighted", "true");
  await expect(
    graph.locator('path[data-provider="secrets"][data-consumer="egress"]'),
  ).toHaveAttribute("data-highlighted", "true");
  await expect(
    graph.locator('path[data-edge-kind="extension"]').first(),
  ).toHaveAttribute("stroke-dasharray", /\d+ \d+ \d+ \d+/);
  const details = page.getByRole("region", { name: "插件详情" });
  await expect(
    details.getByText("secrets", { exact: true }).first(),
  ).toBeVisible();
  await expect(
    details.getByText("storage.v1.StorageService", { exact: true }),
  ).toBeVisible();

  const timeline = page.getByRole("region", { name: "启动时间线" });
  await expect(timeline.locator("svg").first()).toBeVisible();
  await expect(
    timeline.getByText(/关键插件全部就绪/).filter({ visible: true }),
  ).toBeVisible();
  const history = timeline.locator("details").filter({
    has: page.getByRole("img", { name: "secrets 状态区间", exact: true }),
  });
  await history.locator("summary").click();
  await expect(
    history.getByText("等待依赖", { exact: true }).first(),
  ).toBeVisible();
  await expect(
    history.getByText("加载中", { exact: true }).first(),
  ).toBeVisible();
  await expect(history.getByText(/^持续 .*ms$/).first()).toBeVisible();
  await assertBrowserClean();
});

test("运行一小时后仍能区分启动短阶段并查看真实等待依赖和多行诊断", async ({
  page,
}) => {
  const assertBrowserClean = await watchBrowserErrors(page);
  await loginAndWaitForSystem(page);
  const started = Date.now() - 3_600_000;
  const at = (ms: number) => new Date(started + ms).toISOString();
  const diagnostic =
    "插件进程意外退出\nstderr: <em>诊断原文</em>\nexit code: 1";
  await page.route(`**${systemAPI}`, async (route) => {
    const response = await route.fetch();
    const body: { data: ListPluginsResponseJson } = await response.json();
    const storage = body.data.plugins?.find(({ id }) => id === "storage");
    const secrets = body.data.plugins?.find(({ id }) => id === "secrets");
    const models = body.data.plugins?.find(({ id }) => id === "models");
    if (!storage || !secrets || !models)
      throw new Error("插件快照缺少测试所需插件");
    body.data.kernelStartedAt = at(0);
    storage.stateChanges = [
      { sequence: "1", state: "PLUGIN_STATE_RUNNING", changedAt: at(10) },
    ];
    secrets.stateChanges = [
      { sequence: "3", state: "PLUGIN_STATE_RUNNING", changedAt: at(30) },
    ];
    models.state = "PLUGIN_STATE_FAILED";
    models.stateChanges = [
      {
        sequence: "2",
        state: "PLUGIN_STATE_WAITING_DEPENDENCIES",
        changedAt: at(20),
      },
      { sequence: "4", state: "PLUGIN_STATE_LOADING", changedAt: at(40) },
      { sequence: "5", state: "PLUGIN_STATE_RUNNING", changedAt: at(60) },
      {
        sequence: "6",
        state: "PLUGIN_STATE_FAILED",
        changedAt: at(100),
        reason: diagnostic,
      },
    ];
    body.data.plugins = [storage, secrets, models];
    await route.fulfill({ response, json: body });
  });
  await page.getByRole("link", { name: "插件", exact: true }).click();

  const chart = page.getByRole("img", { name: "models 状态区间" });
  const waiting = chart.locator("rect").filter({ hasText: /^等待依赖 ·/ });
  const loading = chart.locator("rect").filter({ hasText: /^加载中 ·/ });
  await expect(waiting).toBeVisible();
  await expect(loading).toBeVisible();
  const waitingBox = await waiting.boundingBox();
  const loadingBox = await loading.boundingBox();
  if (!waitingBox || !loadingBox) throw new Error("启动阶段没有可见区间");
  expect(waitingBox.width).toBeGreaterThanOrEqual(4);
  expect(loadingBox.width).toBeGreaterThanOrEqual(4);
  expect(waitingBox.x + waitingBox.width).toBeLessThanOrEqual(
    loadingBox.x + 0.01,
  );

  const history = page.locator("details").filter({ has: chart });
  await history.locator("summary").click();
  await expect(
    history.getByText("持续 20 ms", { exact: true }).first(),
  ).toBeVisible();
  await expect(
    history.getByText("secrets.v1.SecretService", { exact: true }),
  ).toBeVisible();
  await expect(
    history.getByText("storage.v1.StorageService", { exact: true }),
  ).toHaveCount(0);

  const row = pluginRow(page, "models");
  await row.getByText("状态记录", { exact: true }).click();
  for (const scope of [row.locator("details"), history]) {
    const reason = scope.getByText(diagnostic, { exact: true });
    await expect(reason).toBeVisible();
    expect(await reason.textContent()).toBe(diagnostic);
    await expect(reason).toHaveCSS("white-space", "pre-wrap");
    await expect(reason.locator("em")).toHaveCount(0);
  }
  await assertBrowserClean();
});

test("自动重启达到上限后可手动重试并恢复运行", async ({ browser }) => {
  test.setTimeout(45_000);
  const triggerName = "e2e-secrets-start-failure";
  await withConsole(
    async ({ url, dataDir }) => {
      const page = await browser.newPage({ baseURL: url });
      try {
        const assertBrowserClean = await watchBrowserErrors(page);
        await openPluginPageWithFailure(page);
        const secrets = pluginRow(page, "secrets");
        await expect(
          secrets.getByText(/停止自动重启/).filter({ visible: true }),
        ).toBeVisible({
          timeout: 25_000,
        });
        await unlink(join(dataDir, triggerName));
        await secrets
          .getByRole("button", { name: "重试", exact: true })
          .click();
        await expect(
          secrets.getByRole("cell", { name: "运行中", exact: true }),
        ).toBeVisible();
        const history = page
          .getByRole("region", { name: "启动时间线" })
          .locator("details")
          .filter({
            has: page.getByRole("img", {
              name: "secrets 状态区间",
              exact: true,
            }),
          });
        await history.locator("summary").click();
        await expect(
          history.getByText(/测试密钥插件启动故障/).first(),
        ).toBeVisible();
        await expect(
          history.getByText("用户手动重启插件").first(),
        ).toBeVisible();
        await assertBrowserClean();
      } finally {
        await page.close();
      }
    },
    {
      config: "plugins: {}\n",
      environment: (dataDir) => {
        const trigger = join(dataDir, triggerName);
        writeFileSync(trigger, "", { flag: "wx" });
        return { QISHENG_E2E_SECRETS_START_FAILURE_FILE: trigger };
      },
    },
  );
});
