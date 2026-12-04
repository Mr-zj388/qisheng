import { expect } from "@playwright/test";
import { test } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

test("修改默认智能体的系统提示词并在刷新后读回", async ({ page }) => {
  const token = await issueLoginToken(page.request);
  await page.goto(`/settings#login=${token}`);
  const agents = page.getByRole("region", { name: "智能体" });
  const prompt = agents.getByRole("textbox", { name: "系统提示词" });
  const save = agents.getByRole("button", { name: "保存系统提示词" });
  await expect(prompt).toHaveValue(/通用助手/);

  const custom = "用简明的中文回答。\n提供一个例子。";
  await prompt.fill(custom);
  await save.click();
  await expect(agents.getByRole("status")).toHaveText("已保存");
  await page.reload();
  await expect(prompt).toHaveValue(custom);

  await prompt.fill("");
  await save.click();
  await expect(agents.getByRole("status")).toHaveText("已保存");
  await page.reload();
  await expect(prompt).toHaveValue("");
});
