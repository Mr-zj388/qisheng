import { defineConfig, esmExternalRequirePlugin } from "vite";
import { sharedModules } from "../../../web/shared-modules.ts";

export default defineConfig({
  // 插件包直接在浏览器加载，库模式默认保留依赖中的 process.env.NODE_ENV。
  define: { "process.env.NODE_ENV": JSON.stringify("production") },
  build: {
    lib: { entry: { index: "src/index.ts" }, formats: ["es"] },
    outDir: "../site/dist",
    emptyOutDir: true,
    rolldownOptions: {
      // 依赖中的 CommonJS 通过外壳的 import map 使用同一份 React。
      plugins: [
        esmExternalRequirePlugin({ external: Object.keys(sharedModules) }),
      ],
      output: {
        entryFileNames: "assets/[name]-[hash].js",
        chunkFileNames: "assets/[name]-[hash].js",
        assetFileNames: "assets/[name]-[hash][extname]",
      },
    },
  },
});
