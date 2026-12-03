import { defineConfig } from "vitest/config";

export default defineConfig({
  test: { include: ["web/**/*.test.ts", "plugins/*/web/**/*.test.ts"] },
});
