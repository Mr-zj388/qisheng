import { defineConfig } from "vite";
import { sharedModules } from "../../../web/shared-modules.ts";

export default defineConfig({
  build: {
    lib: { entry: { index: "src/index.ts" }, formats: ["es"] },
    outDir: "../site/dist",
    emptyOutDir: true,
    rolldownOptions: {
      external: Object.keys(sharedModules),
      output: {
        entryFileNames: "assets/[name]-[hash].js",
        chunkFileNames: "assets/[name]-[hash].js",
        assetFileNames: "assets/[name]-[hash][extname]",
      },
    },
  },
});
