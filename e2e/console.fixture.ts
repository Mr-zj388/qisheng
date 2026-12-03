import { spawn } from "node:child_process";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { expect, test as base } from "@playwright/test";

const TRANSIENT_NETWORK_ERRORS = new Set<unknown>([
  "ECONNREFUSED",
  "ECONNRESET",
  "ETIMEDOUT",
  "UND_ERR_SOCKET",
  "UND_ERR_CONNECT_TIMEOUT",
]);

export async function waitForConsoleReady(
  getConsoleURL: () => string | undefined,
) {
  let url = "";
  await expect
    .poll(
      async () => {
        const candidate = getConsoleURL();
        if (!candidate) return false;
        url = candidate;
        const signal = AbortSignal.timeout(1000);
        try {
          return (await fetch(`${url}/readyz`, { signal })).ok;
        } catch (error) {
          if (signal.aborted && error === signal.reason) return false;
          const cause: unknown =
            error instanceof TypeError ? error.cause : undefined;
          if (
            typeof cause === "object" &&
            cause !== null &&
            "code" in cause &&
            TRANSIENT_NETWORK_ERRORS.has(cause.code)
          )
            return false;
          throw error;
        }
      },
      { timeout: 10_000, message: "等待控制台版就绪" },
    )
    .toBe(true);
  return url;
}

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
        // close 在 stderr 排空后发出，进程退出可以打断正在进行的就绪探测。
        let failure: Error | undefined;
        const failed = closed.then(() => {
          failure = new Error(`控制台版未能启动：\n${logs}`, {
            cause: startupError,
          });
          throw failure;
        });
        const ready = waitForConsoleReady(() => {
          if (failure) throw failure;
          const address = /plugin_id=server addr=(127\.0\.0\.1:\d+)/.exec(
            logs,
          )?.[1];
          return address ? `http://${address}` : undefined;
        });
        await use(await Promise.race([ready, failed]));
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
