import { createServer } from "node:http";
import { expect } from "@playwright/test";
import { test } from "./console.fixture";
import { issueLoginToken } from "./login.fixture";

test("网络分区保存代理配置并显示实际连通结果", async ({ page }) => {
  const proxy = createServer((req, res) => {
    if (req.headers["proxy-authorization"] !== "Basic dXNlcjpwYXNz") {
      res.writeHead(407).end();
      return;
    }
    res.writeHead(204).end();
  });
  try {
    const port = await new Promise<number>((resolve, reject) => {
      proxy.once("error", reject);
      proxy.listen(0, "127.0.0.1", () => {
        const address = proxy.address();
        if (address && typeof address !== "string") resolve(address.port);
        else reject(new Error("测试代理未取得端口"));
      });
    });
    const token = await issueLoginToken(page.request);
    await page.goto(`/settings#login=${token}`);
    const network = page.getByRole("region", { name: "网络" });
    const mode = network.getByRole("combobox", { name: "代理模式" });
    await expect(network.getByText("跟随系统", { exact: true })).toBeVisible();
    await mode.click();
    await page.getByText("手动代理", { exact: true }).click();
    const address = `http://127.0.0.1:${port}`;
    await network.getByRole("textbox", { name: "代理地址" }).fill(address);
    await network.getByRole("textbox", { name: "代理用户名" }).fill("user");
    await network.getByLabel("代理密码", { exact: true }).fill("pass");
    await network
      .getByRole("textbox", { name: "例外列表" })
      .fill("example.test, 10.0.0.0/8");
    await expect(network.getByText(/网段条目不生效/)).toBeVisible();
    await network.getByRole("button", { name: "保存网络设置" }).click();
    await expect(network.getByRole("status")).toHaveText("已保存");

    await page.reload();
    await expect(network.getByText("手动代理", { exact: true })).toBeVisible();
    await expect(
      network.getByRole("textbox", { name: "代理地址" }),
    ).toHaveValue(address);
    await expect(
      network.getByRole("textbox", { name: "代理用户名" }),
    ).toHaveValue("user");
    await expect(network.getByLabel("代理密码", { exact: true })).toHaveValue(
      "",
    );
    await expect(network.getByPlaceholder("已保存，留空保留")).toBeVisible();
    await expect(
      network.getByRole("textbox", { name: "例外列表" }),
    ).toHaveValue("example.test, 10.0.0.0/8");

    const testURL = network.getByRole("textbox", { name: "测试网址" });
    const probe = network.getByRole("button", { name: "测试连接" });
    await testURL.fill("http://upstream.test");
    await probe.click();
    await expect(network.getByText("可连通（HTTP 204）")).toBeVisible();
    await expect(network.getByText(`代理 ${address}`)).toBeVisible();

    await network.getByRole("checkbox", { name: "清除已保存的密码" }).check();
    await network.getByRole("button", { name: "保存网络设置" }).click();
    await expect(network.getByPlaceholder("选填")).toBeVisible();
    await probe.click();
    await expect(network.getByText("无法连通")).toBeVisible();
    await expect(network.getByText(`代理 ${address}`)).toBeVisible();

    await testURL.fill(page.url().split("/settings")[0] + "/healthz");
    await probe.click();
    await expect(network.getByText("可连通（HTTP 200）")).toBeVisible();
    await expect(
      network.getByRole("alert").getByText("直连", { exact: true }),
    ).toBeVisible();
  } finally {
    proxy.closeAllConnections();
    await new Promise<void>((done) => proxy.close(() => done()));
  }
});
