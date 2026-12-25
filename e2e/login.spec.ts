import { execFile } from "node:child_process";
import { createHash } from "node:crypto";
import { readdir, readFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { promisify } from "node:util";
import { expect, type Page } from "@playwright/test";
import type { LoginResponseJson } from "../gen/ts/proto/common/v1/login_token_pb";
import { test, waitForPluginReady, withConsole } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

const themePath = "/api/shell/theme-preference";
const requesterPath = "/api/server/requester-probe";
const issuePath = "/api/auth/login-token";

async function visitWithToken(page: Page, origin: string, token: string) {
  const exchange = page.waitForResponse(
    (response) =>
      response.url() === origin + "/login" &&
      response.request().method() === "POST",
  );
  await page.goto(`${origin}/#login=${token}`);
  const response = await exchange;
  await expect(page).toHaveURL(
    origin + (response.ok() ? "/conversations" : "/"),
  );
  return response;
}

test("浏览器使用 qisheng open 登录后，插件控制写接口要求会话绑定的控制令牌", async ({
  page,
  instance,
  request,
}) => {
  const { stdout } = await promisify(execFile)(
    resolve("bin/qisheng-e2e.exe"),
    ["open", "--data-dir", instance.dataDir],
    {
      env: { ...process.env, QISHENG_E2E_CAPTURE_BROWSER_URL: "1" },
      windowsHide: true,
      timeout: 8_000,
    },
  );
  const loginURL = new URL(stdout.trim());
  const loginToken = new URLSearchParams(loginURL.hash.slice(1)).get("login");
  if (loginURL.origin !== instance.url || !loginToken) {
    throw new Error("qisheng open 未返回当前实例的登录地址");
  }
  const response = await visitWithToken(page, instance.url, loginToken);
  expect(response.status()).toBe(200);
  expect(response.headers()["cache-control"]).toBe("no-store");
  const { data }: { data: LoginResponseJson } = await response.json();
  if (!data.controlToken) throw new Error("登录响应未返回控制令牌");

  const pluginsPath = "/api/system/plugins";
  const controlPath = pluginsPath + "/conversations/";
  await waitForPluginReady(page.request, pluginsPath);
  for (const action of ["preview-disable", "disable", "enable", "retry"]) {
    for (const headers of [undefined, { "X-Qisheng-Control-Token": "wrong" }]) {
      const rejected = await page.request.post(controlPath + action, {
        headers,
      });
      expect(rejected.status()).toBe(403);
      expect(await rejected.json()).toMatchObject({
        errorCode: "CONTROL_TOKEN_REQUIRED",
      });
    }
  }
  const tokenHeader = { "X-Qisheng-Control-Token": data.controlToken };
  for (const path of [
    "/api/conversations/control/test/approval-mode",
    "/api/conversations/control/test/runs/run/approvals",
    "/api/conversations/control/test/runs/run/resume",
    "/api/conversations/control/test/runs/run/extend",
    "/api/agents/control/default/approval-mode",
  ]) {
    const method = path.endsWith("approval-mode") ? "PUT" : "POST";
    expect((await request.fetch(path, { method })).status()).toBe(401);
    expect((await page.request.fetch(path, { method })).status()).toBe(403);
    const authorized = await page.request.fetch(path, {
      method,
      headers: tokenHeader,
      data: {},
    });
    expect([404, 422, 400]).toContain(authorized.status());
  }
  const previewPath = controlPath + "preview-disable";
  expect(
    (await request.post(previewPath, { headers: tokenHeader })).status(),
  ).toBe(401);
  expect(
    (await page.request.post(previewPath, { headers: tokenHeader })).status(),
  ).toBe(200);
  const replay = await page.request.post("/login", {
    data: { token: loginToken },
  });
  expect(replay.status()).toBe(401);
  expect(await replay.json()).toMatchObject({ data: null });
  expect((await page.request.post(issuePath)).status()).toBe(401);

  await page.reload();
  const exerciseControl = (actions: string[], clearToken = false) =>
    page.evaluate(
      async ({ moduleName, controlPath, actions, clearToken }) => {
        const sdk: typeof import("../web/packages/ui-sdk/src/index") =
          await import(moduleName);
        if (clearToken) sdk.clearControlToken();
        const results = [];
        for (const action of actions) {
          try {
            await sdk.request(controlPath + action, null, {
              method: "POST",
              requireControlToken: true,
            });
            results.push({ status: 200 });
          } catch (error) {
            if (!(error instanceof sdk.ApiError)) throw error;
            results.push({
              status: error.status,
              message: error.message,
              errorCode: error.errorCode,
            });
          }
        }
        return results;
      },
      { moduleName: "@qisheng/ui-sdk", controlPath, actions, clearToken },
    );
  expect(await exerciseControl(["disable", "enable", "retry"])).toMatchObject([
    { status: 200 },
    { status: 200 },
    { status: 409, errorCode: "PLUGIN_NOT_FAILED" },
  ]);
  expect(await exerciseControl(["retry"], true)).toMatchObject([
    {
      status: 403,
      errorCode: "CONTROL_TOKEN_REQUIRED",
      message: expect.stringContaining("qisheng open"),
    },
  ]);
  expect((await page.request.get(pluginsPath)).status()).toBe(200);
  const event = await page.evaluate(
    (path) =>
      new Promise<string>((resolve, reject) => {
        const stream = new EventSource(path + "/events");
        stream.addEventListener("plugin_state_changed", (event) => {
          stream.close();
          resolve(event.type);
        });
        stream.onerror = () => {
          stream.close();
          reject(new Error("仅凭 Cookie 无法建立插件事件流"));
        };
      }),
    pluginsPath,
  );
  expect(event).toBe("plugin_state_changed");
});

test("未登录时保护 API，健康检查、外壳和声明的静态资源可用", async ({
  page,
  request,
}) => {
  for (const path of [themePath, "/api/unknown", issuePath]) {
    const result = await request.get(path);
    expect(result.status()).toBe(401);
    expect(await result.json()).toMatchObject({
      code: 401,
      errorCode: "UNAUTHORIZED",
      traceId: result.headers()["x-request-id"],
    });
  }
  expect((await request.post(issuePath)).status()).toBe(401);
  for (const [data, code, errorCode] of [
    ["{", 400, "INVALID_JSON"],
    [" ".repeat(2048), 413, "REQUEST_TOO_LARGE"],
    ["{}", 401, "UNAUTHORIZED"],
  ] as const) {
    const result = await request.post("/login", {
      data,
      headers: { "Content-Type": "application/json" },
    });
    expect(result.status()).toBe(code);
    expect(await result.json()).toMatchObject({ code, errorCode });
  }
  for (const path of ["/healthz", "/readyz"]) {
    const result = await request.get(path);
    expect(result.status()).toBe(200);
    expect(await result.text()).toBe("");
  }
  await page.emulateMedia({ colorScheme: "dark" });
  expect((await page.goto("/settings"))?.status()).toBe(200);
  await expect(page.getByRole("heading", { name: "设置" })).toBeVisible();
  await expect(page.getByRole("status")).toContainText("qisheng open");
  await expect(page.getByRole("status")).toContainText("桌面版");
  await expect(page.getByRole("radio", { name: "跟随系统" })).toBeDisabled();
  await expect(page.getByRole("main")).toHaveCSS("color-scheme", "dark");
  const scriptsAndStyles = await page
    .locator('script[type="module"][src], link[rel="stylesheet"]')
    .evaluateAll((elements) =>
      elements.map((el) => el.getAttribute("src") ?? el.getAttribute("href")),
    );
  expect(scriptsAndStyles.length).toBeGreaterThan(0);
  for (const asset of scriptsAndStyles) {
    if (!asset) throw new Error("前端资源没有地址");
    expect((await request.get(asset)).status()).toBe(200);
    expect((await request.get(asset + "/child")).status()).toBe(401);
  }
});

test("通过片段自动登录，令牌不可重放且不进入 Referer 或访问日志", async ({
  page,
  browser,
  request,
  instance,
}) => {
  const token = await issueLoginToken(request);
  const crossOrigin = await request.post("/login", {
    headers: { Origin: "http://127.0.0.1:1" },
    data: { token },
  });
  expect(crossOrigin.status()).toBe(403);

  const response = await visitWithToken(page, instance.url, token);
  expect(response.status()).toBe(200);
  const headers = await response.request().allHeaders();
  expect(headers.referer ?? "").toBe("");
  expect(response.request().postDataJSON()).toEqual({ token });
  const requester = await page.request.get(requesterPath);
  expect(await requester.json()).toMatchObject({
    data: { kind: "REQUESTER_KIND_USER", client: "CLIENT_KIND_BROWSER" },
  });
  expect((await page.request.post(issuePath)).status()).toBe(401);

  const replay = await browser.newPage();
  try {
    const rejected = await visitWithToken(replay, instance.url, token);
    expect(rejected.status()).toBe(401);
    await expect(replay.getByRole("alert")).toContainText("登录失败");
    await expect(replay.getByRole("status")).toContainText("qisheng open");
    expect((await replay.request.get(instance.url + themePath)).status()).toBe(
      401,
    );
  } finally {
    await replay.close();
  }

  const logDir = join(instance.dataDir, "logs");
  const accessLogs = async () => {
    const files = await readdir(logDir);
    return (
      await Promise.all(
        files.map((file) => readFile(join(logDir, file), "utf8")),
      )
    ).join("");
  };
  const exchangeRequestID = (await response.allHeaders())["x-request-id"];
  await expect.poll(accessLogs).toContain(exchangeRequestID);
  const log = await accessLogs();
  expect(log).toContain("HTTP 请求已结束");
  expect(log).not.toContain(token);
  expect(instance.stderr()).not.toContain(token);
});

test("一次性令牌满 30 秒后无法在浏览器登录", async ({
  page,
  request,
  instance,
}) => {
  const token = await issueLoginToken(request);
  expect(
    (await request.post("/api/server/e2e-expire-login-tokens")).status(),
  ).toBe(200);
  const response = await visitWithToken(page, instance.url, token);
  expect(response.status()).toBe(401);
  await expect(page.getByRole("alert")).toContainText("登录失败");
  expect(await page.context().cookies(instance.url)).toEqual([]);
});

test("浏览器 Cookie 按数据目录隔离，两个实例登录互不覆盖", async ({
  page,
  request,
  instance,
}) => {
  await withConsole(async (second) => {
    for (const server of [instance, second]) {
      expect((await page.request.get(server.url + themePath)).status()).toBe(
        401,
      );
      const token = await issueLoginToken(request, server.url);
      const login = await visitWithToken(page, server.url, token);
      expect(login.status()).toBe(200);
      expect((await login.allHeaders())["set-cookie"]).toContain(
        "Max-Age=2592000",
      );
    }
    const names = [instance, second].map(
      ({ dataDir }) =>
        "qisheng_session_" +
        createHash("sha256").update(dataDir).digest("hex").slice(0, 16),
    );
    expect(names[0]).not.toBe(names[1]);
    const cookies = await page.context().cookies(instance.url);
    expect(cookies.map(({ name }) => name).sort()).toEqual(names.sort());
    for (const cookie of cookies) {
      expect(cookie).toMatchObject({
        path: "/",
        httpOnly: true,
        sameSite: "Strict",
      });
      expect(await page.evaluate(() => document.cookie)).not.toContain(
        cookie.name,
      );
    }
    for (const server of [instance, second]) {
      expect((await page.request.get(server.url + themePath)).status()).toBe(
        200,
      );
    }
  });
});
