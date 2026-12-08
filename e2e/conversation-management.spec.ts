import { readFile, readdir } from "node:fs/promises";
import { join } from "node:path";
import { expect } from "@playwright/test";
import {
  browserTest as test,
  collectFailureArtifact,
  withConsole,
} from "./console.fixture";
import { observeConversationEvents } from "./conversation-observation.fixture";
import { issueLoginToken } from "./login.fixture";

test("会话改名、导出、删除和撤销同步到另一个页面", async ({ page }) => {
  await withConsole(async ({ url, dataDir }) => {
    const token = await issueLoginToken(page.request, url);
    expect(
      (await page.request.post(url + "/login", { data: { token } })).status(),
    ).toBe(200);
    await page.goto(url + "/conversations");
    await page.getByRole("button", { name: "新建会话" }).click();
    await expect(page).toHaveURL(/\/conversations\/[\da-f-]+$/);
    const detailURL = new URL(page.url());
    const id = detailURL.pathname.split("/").at(-1);
    const list = page.getByRole("navigation", { name: "会话列表" });
    const peer = await page.context().newPage();
    try {
      if (process.env.CI === "true") {
        const observations = await observeConversationEvents(peer, detailURL);
        collectFailureArtifact("peer-sse.jsonl", () =>
          observations
            .map((observation) => JSON.stringify(observation))
            .join("\n"),
        );
      }
      const connected = peer.waitForResponse(
        (response) =>
          new URL(response.url()).pathname ===
            "/api" + detailURL.pathname + "/events" && response.ok(),
      );
      await peer.goto(detailURL.href);
      await connected;
      await expect(peer.getByRole("textbox", { name: "提问" })).toBeVisible();
      const peerList = peer.getByRole("navigation", { name: "会话列表" });
      const peerItem = peerList.locator(`a[href="${detailURL.pathname}"]`);
      await expect(peerItem).toContainText("日常会话");

      await list
        .locator('a[aria-current="page"]')
        .locator("..")
        .getByRole("button", { name: "管理会话：日常会话" })
        .click();
      await page.getByRole("menuitem", { name: "改名" }).click();
      const dialog = page.getByRole("dialog", { name: "会话改名" });
      const newTitle = "双窗口管理测试";
      await dialog.getByRole("textbox", { name: "会话标题" }).fill(newTitle);
      await dialog.getByRole("button", { name: "保存" }).click();
      await expect(dialog).toBeHidden();
      await expect(peerItem).toContainText(newTitle);

      await page.request.get(
        `${url}/api/conversations?key=ci-probe-secret-key-98765`,
        {
          headers: { "X-Auth-Token": "ci-probe-secret-token-54321" },
        },
      );
      expect(
        false,
        "TEMP CI probe: verify Web E2E failure diagnostics archive",
      ).toBe(true);

      const manage = list.getByRole("button", {
        name: "管理会话：" + newTitle,
      });
      await manage.click();
      const downloading = page.waitForEvent("download");
      await page.getByRole("link", { name: "导出 JSONL" }).click();
      const download = await downloading;
      expect(download.suggestedFilename()).toBe(id + ".jsonl");
      const files = join(dataDir, "plugins", "conversations", "files");
      const sessions = join(files, "sessions");
      const journal = (await readdir(sessions, { recursive: true })).find(
        (entry) => entry.endsWith(id + ".jsonl"),
      );
      if (!journal) throw new Error("找不到会话日志");
      expect(await readFile(await download.path())).toEqual(
        await readFile(join(sessions, journal)),
      );

      await manage.click();
      await page.getByRole("menuitem", { name: "删除" }).click();
      await expect(peer).toHaveURL(url + "/conversations");
      await expect(
        peer.getByText("会话已删除或无法打开", { exact: true }),
      ).toBeVisible();
      await expect(peer.getByRole("log", { name: "会话内容" })).toHaveCount(0);
      await expect(peer.getByRole("textbox", { name: "提问" })).toBeDisabled();
      await expect(peerItem).toHaveCount(0);
      await expect(
        list.getByRole("link", { name: /双窗口管理测试/ }),
      ).toHaveCount(0);
      const archive = await readdir(join(files, "archived_sessions"), {
        recursive: true,
      });
      expect(archive.some((entry) => entry.endsWith(id + ".jsonl"))).toBe(true);
      const globalConnected = peer.waitForResponse(
        (response) =>
          response.url() === url + "/api/conversations/events" && response.ok(),
      );
      await peer.goto(detailURL.href);
      await expect(peer).toHaveURL(url + "/conversations");
      await globalConnected;
      await list.getByRole("button", { name: "撤销" }).click();
      await expect(peerItem).toContainText(newTitle);
      await expect(
        list.getByRole("link", { name: /双窗口管理测试/ }),
      ).toBeVisible();
      expect(await readFile(join(sessions, journal))).toEqual(
        await readFile(await download.path()),
      );
    } finally {
      await peer.close();
    }
  });
});
