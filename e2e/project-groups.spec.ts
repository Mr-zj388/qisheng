import { mkdir, readFile, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { expect, type Page } from "@playwright/test";
import {
  browserTest as test,
  throttlePage,
  withConsole,
} from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

test("登记、拖动和移除项目后，侧栏按登记状态分组", async ({ page }) => {
  await withConsole(async ({ url, dataDir }) => {
    const firstDir = join(dirname(dataDir), "项目甲");
    const secondDir = join(dirname(dataDir), "项目乙");
    await Promise.all([mkdir(firstDir), mkdir(secondDir)]);
    const marker = join(firstDir, "保留.txt");
    await writeFile(marker, "原文件", "utf8");

    const token = await issueLoginToken(page.request, url);
    const login = await page.request.post(url + "/login", { data: { token } });
    expect(login.status()).toBe(200);
    await page.goto(url + "/conversations");
    const sidebar = page.getByRole("navigation", { name: "会话列表" });
    const ungrouped = sidebar.getByRole("region", { name: "未分组" });
    await page.getByRole("button", { name: "新建会话", exact: true }).click();
    const general = ungrouped.getByRole("link", { name: /日常会话/ });
    await expect(general).toBeVisible();

    const register = async (path: string) => {
      await page.getByRole("button", { name: "新建项目", exact: true }).click();
      const dialog = page.getByRole("dialog", { name: "新建项目" });
      await expect(
        dialog.getByRole("button", { name: "选择文件夹" }),
      ).toHaveCount(0);
      await dialog.getByRole("textbox", { name: "项目目录" }).fill(path);
      await dialog.getByRole("button", { name: "创建项目" }).click();
      await expect(dialog).toBeHidden();
    };
    await register(firstDir);
    const first = sidebar.getByRole("region", { name: "项目甲", exact: true });
    await first.getByRole("button", { name: "在「项目甲」中新建会话" }).click();
    const projectConversation = first.getByRole("link", { name: /项目会话/ });
    await expect(projectConversation).toBeVisible();
    const conversationPath = await projectConversation.getAttribute("href");
    expect(conversationPath).toMatch(/^\/conversations\/[\da-f-]+$/);
    await expect(ungrouped.getByRole("link")).toHaveCount(1);

    await register(secondDir);
    const second = sidebar.getByRole("region", { name: "项目乙", exact: true });
    const sections = sidebar.getByRole("region");
    const order = () =>
      sections.evaluateAll((groups) =>
        groups.map((group) => group.getAttribute("aria-label")),
      );
    await expect.poll(order).toEqual(["项目乙", "项目甲", "未分组"]);
    await first
      .getByText("项目甲", { exact: true })
      .dragTo(second.getByText("项目乙", { exact: true }), {
        targetPosition: { x: 5, y: 2 },
      });
    await expect.poll(order).toEqual(["项目甲", "项目乙", "未分组"]);

    const peer = await page.context().newPage();
    try {
      await throttlePage(peer);
      const events = peer.waitForResponse(
        (response) =>
          new URL(response.url()).pathname === "/api/conversations/events" &&
          response.ok(),
      );
      await peer.goto(url + "/conversations");
      await events;
      const peerSidebar = peer.getByRole("navigation", { name: "会话列表" });
      await expect(
        peerSidebar.getByRole("region").first(),
      ).toHaveAccessibleName("项目甲");
      await first.getByRole("button", { name: "管理项目：项目甲" }).click();
      await page.getByRole("menuitem", { name: "改名" }).click();
      const rename = page.getByRole("dialog", { name: "项目改名" });
      await rename.getByRole("textbox", { name: "项目名称" }).fill("交付项目");
      await rename.getByRole("button", { name: "保存" }).click();
      await expect(
        peerSidebar.getByRole("region").first(),
      ).toHaveAccessibleName("交付项目");
    } finally {
      await peer.close();
    }

    await page.reload();
    await expect.poll(order).toEqual(["交付项目", "项目乙", "未分组"]);
    const renamed = sidebar.getByRole("region", { name: "交付项目" });
    await renamed.getByRole("button", { name: "管理项目：交付项目" }).click();
    await page.getByRole("menuitem", { name: "移除" }).click();
    const remove = page.getByRole("dialog", { name: "移除项目" });
    await expect(remove.getByText(/不会删除目录和会话/)).toBeVisible();
    await remove.getByRole("button", { name: "取消" }).click();
    await expect(renamed.getByRole("link", { name: /项目会话/ })).toBeVisible();
    await renamed.getByRole("button", { name: "管理项目：交付项目" }).click();
    await page.getByRole("menuitem", { name: "移除" }).click();
    await remove.getByRole("button", { name: "移除项目" }).click();
    await expect(renamed).toHaveCount(0);
    const moved = ungrouped.getByRole("link", { name: /项目会话/ });
    await expect(moved).toHaveAttribute("href", conversationPath ?? "");
    expect(await readFile(marker, "utf8")).toBe("原文件");
    await register(firstDir);
    await expect(first).toBeVisible();
    await expect(first.getByRole("link")).toHaveCount(0);
    await moved.click();
    await expect(page.getByRole("textbox", { name: "提问" })).toBeVisible();
  });
});

test("项目列表读取失败时保留已知分组，首次失败可重试", async ({ page }) => {
  await withConsole(async ({ url, dataDir }) => {
    const directory = join(dirname(dataDir), "读取失败项目");
    const { projectsURL, projectPath } = await seedProjectGroups(
      page,
      url,
      directory,
    );

    let unavailable = true;
    await page.route(projectsURL, async (route) => {
      if (unavailable) {
        await route.fulfill({
          status: 503,
          json: { code: 503, message: "项目服务暂不可用", data: null },
        });
      } else {
        await route.continue();
      }
    });
    await page.goto(url + "/conversations");
    const sidebar = page.getByRole("navigation", { name: "会话列表" });
    const ungrouped = sidebar.getByRole("region", { name: "未分组" });
    const retry = page.getByRole("button", { name: "重试项目分组" });
    // 默认查询重试用完后，才向用户显示可手动恢复的失败状态。
    await expect(
      page.getByText(/^(项目分组暂不可用|项目服务暂不可用)$/),
    ).toBeVisible({ timeout: 12_000 });
    await expect(
      ungrouped.getByRole("link", { name: /日常会话/ }),
    ).toBeVisible();
    await expect(ungrouped.getByRole("link", { name: /项目会话/ })).toHaveCount(
      0,
    );
    await expect(
      page.getByText("项目分组暂不可用", { exact: true }),
    ).toBeVisible();

    unavailable = false;
    await retry.click();
    const original = sidebar.getByRole("region", { name: "读取失败项目" });
    await expect(
      original.getByRole("link", { name: /项目会话/ }),
    ).toBeVisible();
    await expect(retry).toBeHidden();

    unavailable = true;
    const renamed = await page.request.patch(url + projectPath, {
      data: { name: "恢复后的项目" },
    });
    expect(renamed.status()).toBe(200);
    await expect(
      page.getByText("项目分组更新失败", { exact: true }),
    ).toBeVisible({ timeout: 12_000 });
    await expect(
      original.getByRole("link", { name: /项目会话/ }),
    ).toBeVisible();
    await expect(ungrouped.getByRole("link", { name: /项目会话/ })).toHaveCount(
      0,
    );

    unavailable = false;
    await retry.click();
    await expect(
      sidebar
        .getByRole("region", { name: "恢复后的项目" })
        .getByRole("link", { name: /项目会话/ }),
    ).toBeVisible();
    await expect(retry).toBeHidden();
  });
});

test("项目服务晚就绪时自动恢复分组", async ({ page }) => {
  await withConsole(async ({ url, dataDir }) => {
    const directory = join(dirname(dataDir), "晚就绪项目");
    const { projectsURL } = await seedProjectGroups(page, url, directory);
    let ready = false;
    let attempts = 0;
    await page.route(projectsURL, async (route) => {
      if (ready) return route.continue();
      attempts++;
      await route.fulfill({
        status: 503,
        json: {
          code: 503,
          message: "插件暂不可用",
          errorCode: "SERVICE_UNAVAILABLE",
          data: null,
        },
      });
    });
    await page.goto(url + "/conversations");
    const sidebar = page.getByRole("navigation", { name: "会话列表" });
    const ungrouped = sidebar.getByRole("region", { name: "未分组" });
    const retry = page.getByRole("button", { name: "重试项目分组" });
    const starting = page.getByText("正在等待项目服务启动…", { exact: true });
    await expect(
      page.getByRole("heading", { name: "会话", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("button", { name: "新建会话", exact: true }),
    ).toBeEnabled();
    await expect(starting).toBeVisible();
    await expect(
      ungrouped.getByRole("link", { name: /日常会话/ }),
    ).toBeVisible();
    await expect(ungrouped.getByRole("link", { name: /项目会话/ })).toHaveCount(
      0,
    );
    await expect(retry).toBeHidden();
    // 普通指数退避的第四次尝试至少要等七秒。
    await expect
      .poll(() => attempts, { timeout: 5000 })
      .toBeGreaterThanOrEqual(4);
    ready = true;
    const group = sidebar.getByRole("region", { name: "晚就绪项目" });
    await expect(group.getByRole("link", { name: /项目会话/ })).toBeVisible();
    await expect(starting).toBeHidden();
    await expect(retry).toBeHidden();
  });
});

async function seedProjectGroups(page: Page, url: string, directory: string) {
  await mkdir(directory);
  const token = await issueLoginToken(page.request, url);
  const login = await page.request.post(url + "/login", { data: { token } });
  expect(login.status()).toBe(200);
  const projectsURL = url + "/api/conversations/projects";
  await expect
    .poll(async () => {
      const response = await page.request.get(projectsURL);
      const status = response.status();
      await response.dispose();
      return status;
    })
    .toBe(200);
  const project = await page.request.post(projectsURL, { data: { directory } });
  expect(project.status()).toBe(201);
  const projectPath = project.headers()["location"];
  const projectId = projectPath.split("/").at(-1);
  for (const data of [{ projectId }, {}]) {
    const response = await page.request.post(url + "/api/conversations", {
      data,
    });
    expect(response.status()).toBe(201);
  }
  return { projectsURL, projectPath };
}
