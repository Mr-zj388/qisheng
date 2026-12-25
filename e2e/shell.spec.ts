import { expect } from "@playwright/test";
import type { APIResponse, Page, Response } from "@playwright/test";
import { test } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

test.beforeEach(async ({ page }) => {
  const token = await issueLoginToken(page.request);
  const login = await page.request.post("/login", { data: { token } });
  expect(login.status()).toBe(200);
  const response = await page.request.put("/api/shell/theme-preference", {
    data: { preference: "system" },
  });
  expect(response.status()).toBe(200);
});

test("打开工作台，保存深色设置，跟随系统主题实时变化", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "light" });
  await page.goto("/");
  const main = page.getByRole("main");
  await expect(main.getByRole("heading", { name: "会话" })).toBeVisible();
  await expect(main).toHaveCSS("color-scheme", "light");

  await page.getByRole("link", { name: "设置" }).click();
  await expect(page).toHaveURL(/\/settings$/);
  await expect(page.getByRole("heading", { level: 2 })).toHaveText([
    "主题",
    "智能体",
    "网络",
    "网页搜索（Exa）",
    "MCP 服务",
    "模型服务",
    "工具与审批",
  ]);
  const theme = page.getByRole("radiogroup", { name: "主题" });
  await expect(theme.getByRole("radio", { name: "跟随系统" })).toBeChecked();
  await theme.getByText("深色", { exact: true }).click();
  await expect(main).toHaveCSS("color-scheme", "dark");

  await page.evaluate(() => localStorage.setItem("qisheng.theme", "light"));
  await page.reload();
  await expect(theme.getByRole("radio", { name: "深色" })).toBeChecked();
  await expect(main).toHaveCSS("color-scheme", "dark");

  await theme.getByText("跟随系统", { exact: true }).click();
  await expect(main).toHaveCSS("color-scheme", "light");
  await page.emulateMedia({ colorScheme: "dark" });
  await expect(main).toHaveCSS("color-scheme", "dark");
  await theme.getByText("浅色", { exact: true }).click();
  await expect(theme.getByRole("radio", { name: "浅色" })).toBeChecked();
  await expect(main).toHaveCSS("color-scheme", "light");
});

test("未知页面回落到外壳，入口和哈希资源使用各自的缓存策略", async ({
  page,
}) => {
  const request = page.request;
  const response = await page.goto("/unknown/route");
  if (!response) throw new Error("外壳页面未返回 HTTP 响应");
  expect(response.status()).toBe(200);
  expect(response.headers()["cache-control"]).toBe("no-store");
  await expect(page.getByRole("heading", { name: "工作台" })).toBeVisible();

  const assets = await page
    .locator(
      'script[type="module"],link[rel="stylesheet"],link[rel="modulepreload"]',
    )
    .evaluateAll((elements) =>
      elements.map(
        (element) =>
          element.getAttribute("src") ?? element.getAttribute("href") ?? "",
      ),
    );
  expect(assets).toEqual(
    expect.arrayContaining([
      expect.stringMatching(/\.js$/),
      expect.stringMatching(/\.css$/),
    ]),
  );
  for (const asset of assets) {
    expect(asset).toMatch(/^\/plugins\/shell\/assets\/.+-[\w-]+\.(js|css)$/);
    const result = await request.get(asset);
    expect(result.status()).toBe(200);
    expect(result.headers()["cache-control"]).toBe(
      "public, max-age=31536000, immutable",
    );
  }

  expect((await request.get("/plugins/shell/assets/missing.js")).status()).toBe(
    404,
  );
  expect(
    (await request.get("/plugins/unknown/assets/missing.js")).status(),
  ).toBe(404);
  expect((await request.get("/api/unknown")).status()).toBe(404);

  const shellEntry = await request.get("/plugins/shell/");
  expect(shellEntry.status()).toBe(200);
  expect(getNonce(shellEntry)).not.toBe(getNonce(response));
});

test("减少动态效果时缩短长动效", async ({ page }) => {
  await page.emulateMedia({ reducedMotion: "no-preference" });
  await page.goto("/settings");
  await expect(page.getByRole("heading", { name: "设置" })).toBeVisible();
  const durations = () =>
    page.locator("html").evaluate((element) => {
      const styles = getComputedStyle(element);
      return ["instant", "fast", "normal", "slow"].map((tier) => {
        const value = styles
          .getPropertyValue(`--motion-duration-${tier}`)
          .trim();
        return parseFloat(value) * (value.endsWith("ms") ? 1 : 1000);
      });
    });
  await expect.poll(durations).toEqual([100, 160, 240, 360]);
  await page.emulateMedia({ reducedMotion: "reduce" });
  await expect.poll(durations).toEqual([100, 160, 160, 160]);
});

type CspViolation = { directive: string; blockedURI: string };
declare global {
  interface Window {
    cspViolations: CspViolation[];
  }
}

function getNonce(response: Response | APIResponse) {
  const nonce = response
    .headers()
    ["content-security-policy"]?.match(/'nonce-([^']+)'/)?.[1];
  if (!nonce) throw new Error("响应未提供有效的 CSP nonce");
  return nonce;
}

function cspViolations(page: Page) {
  return page.evaluate(() => window.cspViolations);
}

test("外壳样式使用每次响应的 nonce，CSP 拦截外部图片和脚本", async ({
  page,
}) => {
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
  const response = await page.goto("/settings");
  if (!response) throw new Error("设置页未返回 HTTP 响应");
  const nonce = getNonce(response);
  await expect(page.getByRole("radio", { name: "跟随系统" })).toBeChecked();
  await page.getByText("深色", { exact: true }).click();
  await expect(page.getByRole("main")).toHaveCSS("color-scheme", "dark");

  const styles = await page
    .locator("style")
    .evaluateAll((elements) =>
      elements.map((style) =>
        style instanceof HTMLElement ? style.nonce : "",
      ),
    );
  expect(styles.length).toBeGreaterThan(0);
  expect([...new Set(styles)]).toEqual([nonce]);
  expect(await cspViolations(page)).toEqual([]);

  const external = "https://example.invalid";
  const requests: string[] = [];
  await page.route(`${external}/**`, (route) => {
    requests.push(route.request().url());
    return route.abort();
  });
  await page.evaluate((origin) => {
    const image = document.createElement("img");
    image.src = `${origin}/image.png`;
    const script = document.createElement("script");
    script.src = `${origin}/script.js`;
    document.body.append(image, script);
  }, external);
  await expect
    .poll(() => cspViolations(page))
    .toEqual(
      expect.arrayContaining([
        { directive: "img-src", blockedURI: `${external}/image.png` },
        { directive: "script-src-elem", blockedURI: `${external}/script.js` },
      ]),
    );
  expect(await cspViolations(page)).toHaveLength(2);
  expect(requests).toEqual([]);
});
