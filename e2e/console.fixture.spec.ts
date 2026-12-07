import { once } from "node:events";
import { createServer } from "node:http";
import { expect, test } from "@playwright/test";
import { waitForConsoleReady, waitForPluginReady } from "./console.fixture";

for (const target of ["控制台", "插件"]) {
  test(`${target}就绪探测在单次超时和连接断开后继续等待`, async ({
    request,
  }) => {
    let requests = 0;
    const server = createServer((_, response) => {
      requests++;
      if (requests === 1) return;
      if (requests === 2) {
        response.destroy();
        return;
      }
      response.writeHead(requests === 3 ? 503 : 200).end();
    });
    try {
      await once(server.listen(0, "127.0.0.1"), "listening");
      const address = server.address();
      if (address === null || typeof address === "string")
        throw new Error("测试端口不可用");
      const url = `http://127.0.0.1:${address.port}`;
      if (target === "控制台")
        await expect(waitForConsoleReady(() => url)).resolves.toBe(url);
      else await waitForPluginReady(request, url);
      expect(requests).toBe(4);
    } finally {
      const closed = once(server, "close");
      server.close();
      server.closeAllConnections();
      await closed;
    }
  });
}

test("插件就绪探测在发出响应头后断流时继续等待", async ({ request }) => {
  let requests = 0;
  const server = createServer((_, response) => {
    if (++requests === 1) {
      response.writeHead(200, { "Content-Length": 8 });
      response.write("x", () => response.socket?.end());
      return;
    }
    response.writeHead(200).end();
  });
  try {
    await once(server.listen(0, "127.0.0.1"), "listening");
    const address = server.address();
    if (address === null || typeof address === "string")
      throw new Error("测试端口不可用");
    await waitForPluginReady(request, `http://127.0.0.1:${address.port}`);
    expect(requests).toBe(2);
  } finally {
    const closed = once(server, "close");
    server.close();
    server.closeAllConnections();
    await closed;
  }
});

test("就绪探测直接传递进程失败和日志", async () => {
  const failure = new Error("控制台版未能启动：\n数据目录不可访问");
  await expect(
    waitForConsoleReady(() => {
      throw failure;
    }),
  ).rejects.toBe(failure);
});

test("就绪探测直接报告无效地址", async () => {
  await expect(waitForConsoleReady(() => "invalid")).rejects.toThrow(TypeError);
});
