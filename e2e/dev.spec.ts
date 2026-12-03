import { exec, spawn } from "node:child_process";
import { cp, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { basename, dirname, join, resolve } from "node:path";
import { promisify } from "node:util";
import { expect, test as base } from "@playwright/test";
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
  development: [
    async ({}, use) => {
      const dir = await mkdtemp(join(tmpdir(), "qs-dev-"));
      try {
        for (const path of [
          "package.json",
          "pnpm-lock.yaml",
          "pnpm-workspace.yaml",
          "tsconfig.json",
          "scripts/dev.mjs",
          "plugins/shell/web",
          "plugins/system/web",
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
        const { stdout: store } = await run("corepack pnpm store path");
        await run(
          "corepack pnpm --filter @qisheng/plugin-shell... --filter @qisheng/plugin-system... install --offline --frozen-lockfile --frozen-store --ignore-scripts",
          {
            cwd: dir,
            env: {
              ...process.env,
              PNPM_CONFIG_STORE_DIR: dirname(store.trim()),
            },
          },
        );
        const child = spawn(
          process.execPath,
          ["scripts/dev.mjs", devBinary, join(dir, "data")],
          { cwd: dir, stdio: ["ignore", "pipe", "pipe"], windowsHide: true },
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
        await rm(dir, { recursive: true, force: true, maxRetries: 5 });
      }
    },
    { timeout: 60_000 },
  ],
});

test("通过奇胜登录并热更新外壳和 system 源码", async ({
  development: { dir, url },
  page,
}) => {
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
  await expect(page).toHaveURL(url + "/");
  const hmrURL = url.replace("http:", "ws:") + "/plugins/shell/dev/hmr";
  expect(sockets.map((address) => address.split("?")[0])).toEqual([hmrURL]);
  const documentTime = await page.evaluate(() => performance.timeOrigin);

  await expect(
    page.getByRole("heading", { name: "工作台", exact: true }),
  ).toBeVisible();
  await editSource(
    join(dir, "plugins/shell/web/src/ShellLayout.tsx"),
    'className="shell__heading">工作台',
    'className="shell__heading">工作台热更新',
  );
  await expect(
    page.getByRole("heading", { name: "工作台热更新" }),
  ).toBeVisible();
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
  expect(errors).toEqual([]);
  await expect(page.locator("html")).not.toHaveAttribute("data-csp-violation");
});
