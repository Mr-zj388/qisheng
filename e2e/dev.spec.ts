import { exec, spawn } from "node:child_process";
import { cp, mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { basename, dirname, join, resolve } from "node:path";
import { promisify } from "node:util";
import { expect, test as base, type Request } from "@playwright/test";
import { waitForConsoleReady } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

const devBinary = resolve("bin/qisheng-dev-e2e.exe");
const run = promisify(exec);

async function editSource(path: string, before: string, after: string) {
  const original = await readFile(path, "utf8");
  expect(original).toContain(before);
  await writeFile(path, original.replace(before, after), "utf8");
}

const test = base.extend<{ development: { dir: string; url: string } }>({
  page: async ({ page }, use, testInfo) => {
    const messages: string[] = [];
    const failedRequests: string[] = [];
    const startupResponses: string[] = [];
    const pending = new Set<Request>();
    page.on("console", (message) =>
      messages.push(`[${message.type()}] ${message.text()}`),
    );
    page.on("pageerror", (error) =>
      messages.push(`[pageerror] ${error.message}`),
    );
    page.on("request", (request) => pending.add(request));
    page.on("requestfinished", (request) => pending.delete(request));
    page.on("requestfailed", (request) => {
      pending.delete(request);
      failedRequests.push(
        `${requestLabel(request)}: ${request.failure()?.errorText}`,
      );
    });
    page.on("response", (response) => {
      const { pathname } = new URL(response.url());
      const detail = `${response.status()} ${requestLabel(response.request())}`;
      if (response.status() >= 400) failedRequests.push(detail);
      if (["/", "/login", "/api/shell/theme-preference"].includes(pathname))
        startupResponses.push(detail);
    });
    await use(page);
    if (testInfo.status === testInfo.expectedStatus) return;

    const state = await page
      .evaluate(() => ({
        origin: location.origin,
        path: location.pathname,
        hasLoginFragment: new URLSearchParams(location.hash.slice(1)).has(
          "login",
        ),
        readyState: document.readyState,
        rootMounted: Boolean(
          document.getElementById("root")?.firstElementChild,
        ),
        navigation: document.querySelector("nav")?.innerText,
        text: document.body?.innerText.slice(0, 500),
      }))
      .catch((error: Error) => ({ snapshotError: error.message }));
    const diagnostics = JSON.stringify(
      {
        state,
        startupResponses: startupResponses.slice(-12),
        failedRequests: failedRequests.slice(-20),
        pendingRequests: [...pending].slice(0, 20).map(requestLabel),
        console: messages.slice(-20),
      },
      null,
      2,
    ).replace(/([#?&](?:login|token)=)[^&#\s"'<>]+/g, "$1[已隐藏]");
    // 附件正文在 CI 终端会被截断，同时输出本次失败的诊断摘要。
    console.error("浏览器诊断\n" + diagnostics);
    await testInfo.attach("浏览器诊断", {
      body: diagnostics,
      contentType: "application/json",
    });
  },
  development: [
    async ({}, use, testInfo) => {
      // 与工程的 pnpm 存储同卷时可创建硬链接，避免系统临时盘触发跨卷复制。
      const dir = await mkdtemp(join(dirname(devBinary), "qs-dev-"));
      const start = performance.now();
      const phases: string[] = [];
      const phase = (label: string) =>
        phases.push(Math.round(performance.now() - start) + " ms " + label);
      try {
        phase("复制工作区源码");
        for (const path of [
          "package.json",
          "pnpm-lock.yaml",
          "pnpm-workspace.yaml",
          "tsconfig.json",
          "scripts/dev.mjs",
          "plugins/shell/web",
          "plugins/system/web",
          "plugins/egress/web",
          "plugins/agents/web",
          "plugins/conversations/web",
          "web",
          "gen/ts",
        ]) {
          await cp(path, join(dir, path), {
            recursive: true,
            dereference: true,
            filter: (source) => basename(source) !== "node_modules",
          });
        }
        // 按锁文件从现有缓存离线建立依赖链接，使 workspace 包也指向临时目录。
        phase("查找 pnpm 存储");
        const { stdout: store } = await run("corepack pnpm store path");
        phase("离线安装依赖");
        await run(
          "corepack pnpm --filter @qisheng/plugin-shell... --filter @qisheng/plugin-system... --filter @qisheng/plugin-egress... --filter @qisheng/plugin-agents... --filter @qisheng/plugin-conversations... install --offline --frozen-lockfile --frozen-store --ignore-scripts",
          {
            cwd: dir,
            env: {
              ...process.env,
              PNPM_CONFIG_STORE_DIR: dirname(store.trim()),
            },
          },
        );
        phase("准备测试插件");
        // 当前组合只登记第一个插件。两个源码目录都能被 Vite 发现。
        for (const id of ["testplugin", "unloaded"]) {
          const src = join(dir, "plugins", id, "web/src");
          await mkdir(src, { recursive: true });
          await writeFile(
            join(src, "index.ts"),
            'export { ItemPage } from "./ItemPage.tsx";\n',
          );
          await writeFile(
            join(src, "ItemPage.tsx"),
            "export function ItemPage() { return <h1>开发测试条目</h1>; }\n",
          );
        }
        phase("启动 Vite 和 Go");
        const child = spawn(
          process.execPath,
          ["scripts/dev.mjs", devBinary, join(dir, "data")],
          {
            cwd: dir,
            env: { ...process.env, QISHENG_E2E_TEST_PAGES: "1" },
            stdio: ["ignore", "pipe", "pipe"],
            windowsHide: true,
          },
        );
        const closed = new Promise<void>((done) =>
          child.once("close", () => done()),
        );
        let logs = "";
        for (const stream of [child.stdout, child.stderr]) {
          stream
            .setEncoding("utf8")
            .on("data", (message: string) => (logs += message));
        }
        child.on("error", (error) => (logs += String(error)));
        try {
          const url = await waitForConsoleReady(() => {
            if (child.exitCode !== null) throw new Error(logs);
            const addr = /plugin_id=server addr=(127\.0\.0\.1:\d+)/.exec(
              logs,
            )?.[1];
            return addr && "http://" + addr;
          });
          phase("Go 已就绪，检查 Vite 转发");
          const viteClient = await fetch(
            url + "/plugins/shell/dev/@vite/client",
            {
              signal: AbortSignal.timeout(10_000),
            },
          );
          await viteClient.body?.cancel();
          expect(viteClient.ok, "Go 应成功转发已预热的 Vite 客户端模块").toBe(
            true,
          );
          phase("开发环境已就绪");
          await use({ dir, url });
        } finally {
          child.kill();
          await closed;
          await test.info().attach("开发进程日志", {
            body: logs,
            contentType: "text/plain",
          });
        }
      } finally {
        await testInfo.attach("开发环境准备阶段", {
          body: phases.join("\n"),
          contentType: "text/plain",
        });
        await rm(dir, { recursive: true, force: true, maxRetries: 5 });
      }
    },
    { timeout: 60_000 },
  ],
});

function requestLabel(request: Request) {
  const { origin, pathname } = new URL(request.url());
  return `${request.method()} ${origin}${pathname}`;
}

test("通过奇胜登录后加载插件页面并热更新外壳、插件页和网络设置", async ({
  development: { dir, url },
  page,
}) => {
  // 先让浏览器加载完整的 Vite 模块图，再签发只有 30 秒有效期的令牌。
  const home = await page.goto(url + "/?warmup");
  expect(home?.status(), "Go 应返回开发外壳入口").toBe(200);
  await expect(
    page.getByRole("heading", { name: "工作台", exact: true }),
  ).toBeVisible({ timeout: 15_000 });

  const pluginEntry = "/plugins/testplugin/dev/index.js";
  const pluginSource =
    "/plugins/shell/dev/plugins/testplugin/web/src/ItemPage.tsx";
  for (const path of [pluginEntry, pluginSource + "?raw"]) {
    expect((await page.request.get(url + path)).status()).toBe(401);
  }
  const token = await issueLoginToken(page.request, url);
  const sockets: string[] = [];
  const loginRequests: string[] = [];
  const errors: string[] = [];
  page.on("websocket", (socket) => sockets.push(socket.url()));
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("request", (request) => {
    if (
      request.method() === "POST" &&
      new URL(request.url()).pathname === "/login"
    )
      loginRequests.push(request.url());
  });
  await page.addInitScript(() => {
    document.addEventListener(
      "securitypolicyviolation",
      ({ effectiveDirective }) => {
        document.documentElement.setAttribute(
          "data-csp-violation",
          effectiveDirective,
        );
      },
    );
  });
  await page.goto(`${url}/#login=${token}`);
  const nav = page.getByRole("link", { name: "插件", exact: true });
  await expect(nav).toBeVisible({ timeout: 15_000 });
  await expect(page).toHaveURL(url + "/conversations");
  const hmrURL = url.replace("http:", "ws:") + "/plugins/shell/dev/hmr";
  expect(sockets.map((address) => address.split("?")[0])).toEqual([hmrURL]);
  const documentTime = await page.evaluate(() => performance.timeOrigin);

  await expect(
    page.getByRole("heading", { name: "会话", exact: true }),
  ).toBeVisible();
  await editSource(
    join(dir, "plugins/shell/web/src/ShellLayout.tsx"),
    'className="shell__brand">奇胜',
    'className="shell__brand">奇胜热更新',
  );
  await expect(page.getByText("奇胜热更新", { exact: true })).toBeVisible();
  await nav.click();
  await expect(
    page.getByRole("columnheader", { name: "名称", exact: true }),
  ).toBeVisible();
  await editSource(
    join(dir, "plugins/system/web/src/PluginListPage.tsx"),
    'title: "名称"',
    'title: "名称热更新"',
  );
  await expect(
    page.getByRole("columnheader", { name: "名称热更新" }),
  ).toBeVisible();
  expect(await page.evaluate(() => performance.timeOrigin)).toBe(documentTime);
  expect(loginRequests).toEqual([url + "/login"]);
  expect((await page.request.get(url + "/api/system/plugins")).status()).toBe(
    200,
  );
  await page.getByRole("link", { name: "设置", exact: true }).click();
  await expect(
    page
      .getByRole("region", { name: "智能体" })
      .getByRole("textbox", { name: "系统提示词" }),
  ).toBeVisible();
  const network = page.getByRole("region", { name: "网络" });
  await expect(
    network.getByRole("combobox", { name: "代理模式" }),
  ).toBeVisible();
  await editSource(
    join(dir, "plugins/egress/web/src/NetworkSettings.tsx"),
    'label="代理模式"',
    'label="代理模式热更新"',
  );
  await expect(
    network.getByRole("combobox", { name: "代理模式热更新" }),
  ).toBeVisible();
  expect(await page.evaluate(() => performance.timeOrigin)).toBe(documentTime);
  expect(errors).toEqual([]);
  await expect(page.locator("html")).not.toHaveAttribute("data-csp-violation");

  for (const path of [
    "/plugins/unloaded/dev/index.js",
    "/plugins/shell/dev/plugins/unloaded/web/src/ItemPage.tsx",
    "/plugins/auth/dev/index.js",
    "/plugins/shell/dev/plugins/testplugin/web/package.json",
  ]) {
    expect((await page.request.get(url + path)).status(), path).toBe(404);
  }
  const entry = await page.request.get(url + pluginEntry);
  expect(entry.status()).toBe(200);
  expect(await entry.text()).toContain(pluginSource);
  await page.goto(url + "/testplugin/items/demo");
  await expect(
    page.getByRole("heading", { name: "开发测试条目" }),
  ).toBeVisible();
});
