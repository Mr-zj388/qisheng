import { defineConfig } from "vite";

export default defineConfig({
  base: "/plugins/shell/",
  html: { cspNonce: "{{.Nonce}}" },
  // 入口和资源一同替换，未构建提示保留在 dist 外。
  build: {
    outDir: "../site/dist",
    emptyOutDir: true,
    rolldownOptions: {
      onLog(level, log, handler) {
        // 依赖用 use client 标记服务端组件边界，纯浏览器入口无需保留该指令。
        if (
          log.code === "MODULE_LEVEL_DIRECTIVE" &&
          log.message.includes('"use client"')
        )
          return;
        handler(level, log);
      },
      output: {
        codeSplitting: {
          groups: [
            {
              name: "react",
              test: /[\\/]node_modules[\\/](react|react-dom|scheduler)[\\/]/,
            },
          ],
        },
      },
    },
  },
});
