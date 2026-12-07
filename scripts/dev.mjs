import { spawn } from "node:child_process";
import { realpath } from "node:fs/promises";
import { createRequire } from "node:module";
import { resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const [binary, dataDir] = process.argv.slice(2);
// Windows 的 TEMP 可能含 8.3 短路径，Vite 的严格文件检查会拒绝这类路径。
const root = await realpath(fileURLToPath(new URL("..", import.meta.url)));
const requireFromShell = createRequire(
  resolve(root, "plugins/shell/web/package.json"),
);
const { createServer } = await import(
  pathToFileURL(requireFromShell.resolve("vite")).href
);

let stopping = false;
let backend;
function stop() {
  if (stopping) return;
  stopping = true;
  // 关闭专用管道即可让 Go 走内核的正常卸载流程。
  backend?.stdin.end();
}
process.on("SIGINT", stop);

try {
  const vite = await createServer({
    configFile: resolve(root, "plugins/shell/web/vite.dev.config.ts"),
  });
  try {
    await vite.listen();
    // 首次扫描依赖可能超过 Go 转发的响应头期限，先完成客户端模块预热。
    await vite.transformRequest("/@vite/client");
    if (!stopping) {
      const server = vite.httpServer;
      const { port } = server.address();
      const args = ["--data-dir", resolve(dataDir)];
      backend = spawn(
        resolve(binary),
        ["serve", "--profile", "headless", ...args],
        {
          env: { ...process.env, QISHENG_VITE_PORT: String(port) },
          stdio: ["pipe", "inherit", "inherit"],
          windowsHide: true,
        },
      );
      backend.stdin.on("error", (error) => {
        if (error.code !== "EPIPE") console.error(error);
      });
      server.once("close", stop);
      server.on("error", (error) => {
        console.error("Vite 开发服务器出错", error);
        process.exitCode = 1;
        stop();
      });
      console.log(`Vite 已在 127.0.0.1:${port} 启动。`);
      console.log(`在另一个终端登录：${binary} open --data-dir "${dataDir}"`);
      const code = await new Promise((done, reject) => {
        backend.once("error", reject);
        backend.once("exit", (code, signal) =>
          done(code ?? (stopping && signal === "SIGINT" ? 0 : 1)),
        );
      });
      process.exitCode ||= code;
    }
  } finally {
    await vite.close();
  }
} catch (error) {
  console.error("开发模式出错", error);
  process.exitCode = 1;
} finally {
  process.off("SIGINT", stop);
}
