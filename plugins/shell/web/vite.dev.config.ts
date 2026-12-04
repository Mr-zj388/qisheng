import { fileURLToPath } from "node:url";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

const shell = "plugins/shell/web";
const system = "plugins/system/web";
const egress = "plugins/egress/web";

export default defineConfig({
  root: fileURLToPath(new URL("../../../", import.meta.url)),
  base: "/plugins/shell/dev/",
  appType: "mpa",
  publicDir: false,
  envDir: false,
  html: { cspNonce: "{{.Nonce}}" },
  plugins: [
    react(),
    {
      name: "qisheng-dev-shell-entry",
      transformIndexHtml: {
        order: "pre",
        handler(html) {
          // 外壳 HTML 由 Go 在多个页面路由上返回，入口需要绝对路径。
          return html.replace(
            'src="./src/main.tsx"',
            `src="/${shell}/src/main.tsx"`,
          );
        },
      },
    },
  ],
  resolve: {
    alias: {
      react: fileURLToPath(new URL("./node_modules/react", import.meta.url)),
      "react-dom": fileURLToPath(
        new URL("./node_modules/react-dom", import.meta.url),
      ),
    },
  },
  optimizeDeps: {
    entries: [
      shell + "/index.html",
      system + "/src/index.ts",
      egress + "/src/index.ts",
    ],
  },
  server: {
    host: "127.0.0.1",
    port: 0,
    cors: false,
    forwardConsole: false,
    ws: { path: "hmr" },
    watch: {
      ignored: [
        // Vite 配置与 Go 使用同一次启动时选定的地址，修改配置后重新运行 task dev。
        "**/vite.dev.config.ts",
        "**/site/dist/**",
      ],
    },
    fs: {
      strict: "extended",
      allow: [
        shell + "/index.html",
        shell + "/src",
        system + "/src",
        egress + "/src",
        "web/packages/ui-sdk",
        "gen/ts",
        "node_modules",
      ],
    },
  },
});
