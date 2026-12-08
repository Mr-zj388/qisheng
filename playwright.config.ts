import { join } from "node:path";
import { defineConfig } from "@playwright/test";

const ci = process.env.CI === "true";
const networkDir = process.env.PLAYWRIGHT_NETWORK_DIR;
const workerIndex = process.env.TEST_WORKER_INDEX;

export default defineConfig({
  testDir: "./e2e",
  use: {
    browserName: "chromium",
    trace: ci ? "retain-on-failure" : "off",
    screenshot: ci ? "only-on-failure" : "off",
    launchOptions:
      ci && networkDir && workerIndex !== undefined
        ? {
            args: [
              `--log-net-log=${join(networkDir, `playwright-netlog-${workerIndex}.json`)}`,
              "--net-log-max-size-mb=5",
            ],
          }
        : undefined,
  },
  workers: 1,
});
