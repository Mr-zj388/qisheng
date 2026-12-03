import { spawn } from "node:child_process";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { expect, test } from "@playwright/test";
import { waitForConsoleReady } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

const devBinary = resolve("bin/qisheng-dev-e2e.exe");

async function withSourceEdit(
  path: string,
  before: string,
  after: string,
  verify: () => Promise<void>,
) {
  const original = await readFile(path, "utf8");
  expect(original).toContain(before);
  try {
    await writeFile(path, original.replace(before, after), "utf8");
    await verify();
  } finally {
    await writeFile(path, original, "utf8");
  }
}

test("通过奇胜登录并热更新外壳和 system 源码", async ({ page }) => {
  const dir = await mkdtemp(join(tmpdir(), "qs-dev-"));
  const child = spawn(process.execPath, ["scripts/dev.mjs", devBinary, dir], {
    stdio: ["ignore", "pipe", "pipe"],
    windowsHide: true,
  });
  const closed = new Promise<void>((done) => child.once("close", () => done()));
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
      const addr = /plugin_id=server addr=(127\.0\.0\.1:\d+)/.exec(logs)?.[1];
      return addr && "http://" + addr;
    });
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

    await withSourceEdit(
      "plugins/shell/web/src/ShellLayout.tsx",
      'className="shell__heading">工作台',
      'className="shell__heading">工作台热更新',
      async () => {
        await expect(
          page.getByRole("heading", { name: "工作台热更新" }),
        ).toBeVisible();
      },
    );
    await expect(
      page.getByRole("heading", { name: "工作台", exact: true }),
    ).toBeVisible();
    await nav.click();
    await expect(
      page.getByRole("heading", { name: "插件", exact: true }),
    ).toBeVisible();
    await withSourceEdit(
      "plugins/system/web/src/PluginListPage.tsx",
      'title: "名称"',
      'title: "名称热更新"',
      async () => {
        await expect(
          page.getByRole("columnheader", { name: "名称热更新" }),
        ).toBeVisible();
      },
    );
    await expect(
      page.getByRole("columnheader", { name: "名称", exact: true }),
    ).toBeVisible();
    expect(await page.evaluate(() => performance.timeOrigin)).toBe(
      documentTime,
    );
    expect(loginRequests).toEqual([url + "/login"]);
    expect((await page.request.get(url + "/api/system/plugins")).status()).toBe(
      200,
    );
    expect(errors).toEqual([]);
    await expect(page.locator("html")).not.toHaveAttribute(
      "data-csp-violation",
    );
  } finally {
    await page.close();
    child.kill();
    await closed;
    await test
      .info()
      .attach("开发进程日志", { body: logs, contentType: "text/plain" });
    await rm(dir, { recursive: true, force: true, maxRetries: 5 });
  }
});
