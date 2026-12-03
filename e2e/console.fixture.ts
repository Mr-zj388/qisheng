import { spawn } from "node:child_process";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { expect, test as base } from "@playwright/test";

export const test = base.extend<object, { consoleURL: string }>({
  consoleURL: [
    async ({}, use) => {
      const directory = await mkdtemp(join(tmpdir(), "qisheng-browser-"));
      const child = spawn(
        resolve("bin/qisheng.exe"),
        [
          "serve",
          "--profile",
          "headless",
          "--data-dir",
          join(directory, "data"),
        ],
        {
          cwd: directory,
          stdio: ["ignore", "ignore", "pipe"],
          windowsHide: true,
        },
      );
      const closed = new Promise<void>((done) =>
        child.once("close", () => done()),
      );
      let logs = "";
      let startupError: Error | undefined;
      child.on("error", (error) => {
        startupError = error;
      });
      child.stderr.setEncoding("utf8").on("data", (chunk: string) => {
        logs += chunk;
      });
      try {
        let url = "";
        await expect
          .poll(
            async () => {
              if (startupError || child.exitCode !== null) {
                throw new Error(`控制台版未能启动：\n${logs}`, {
                  cause: startupError,
                });
              }
              const address = /plugin_id=server addr=(127\.0\.0\.1:\d+)/.exec(
                logs,
              )?.[1];
              if (!address) return false;
              url = `http://${address}`;
              return (
                await fetch(`${url}/readyz`, {
                  signal: AbortSignal.timeout(1000),
                })
              ).ok;
            },
            { timeout: 10_000, message: "等待控制台版就绪" },
          )
          .toBe(true);
        await use(url);
      } finally {
        child.kill();
        await closed;
        await rm(directory, { recursive: true, force: true });
      }
    },
    { scope: "worker" },
  ],
  baseURL: async ({ consoleURL }, use) => {
    await use(consoleURL);
  },
});
