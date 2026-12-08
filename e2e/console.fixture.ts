import { spawn } from "node:child_process";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import {
  errors,
  expect,
  test as base,
  type APIRequestContext,
  type Page,
  type TestInfo,
} from "@playwright/test";

const TRANSIENT_NETWORK_ERRORS = new Set<unknown>([
  "ECONNREFUSED",
  "ECONNRESET",
  "ETIMEDOUT",
  "UND_ERR_SOCKET",
  "UND_ERR_CONNECT_TIMEOUT",
]);

type FailureArtifacts = Map<() => string, string>;
const failureArtifacts = new WeakMap<TestInfo, FailureArtifacts>();

export function collectFailureArtifact(filename: string, read: () => string) {
  failureArtifacts.get(base.info())?.set(read, filename);
}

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

export async function waitForPluginReady(
  request: APIRequestContext,
  path: string,
) {
  await expect
    .poll(
      async () => {
        const response = await request
          .get(path, { timeout: 1000 })
          .catch((error: unknown) => {
            if (
              error instanceof errors.TimeoutError ||
              (error instanceof Error &&
                ("code" in error
                  ? TRANSIENT_NETWORK_ERRORS.has(error.code)
                  : /^apiRequestContext\.get: aborted(?:\r?\n|$)/.test(
                      error.message,
                    )))
            ) {
              return undefined;
            }
            throw error;
          });
        if (!response) return false;
        const status = response.status();
        await response.dispose();
        if (status !== 200 && status !== 503)
          throw new Error(`等待 ${path} 就绪时返回 HTTP ${status}`);
        return status === 200;
      },
      { message: `等待 ${path} 就绪` },
    )
    .toBe(true);
}

export interface ConsoleInstance {
  url: string;
  dataDir: string;
  stderr: () => string;
  accessLog: () => string;
}

interface ConsoleOptions {
  config?: string;
  environment?: (dataDir: string) => NodeJS.ProcessEnv;
}

export async function withConsole(
  use: (instance: ConsoleInstance) => Promise<void>,
  { config, environment }: ConsoleOptions = {},
) {
  const directory = await mkdtemp(join(tmpdir(), "qs-"));
  const dataDir = join(directory, "data");
  try {
    if (config !== undefined) {
      await mkdir(dataDir);
      await writeFile(join(dataDir, "config.yaml"), config, "utf8");
    }
    await runConsole(directory, dataDir, use, environment?.(dataDir));
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

async function runConsole(
  directory: string,
  dataDir: string,
  use: (instance: ConsoleInstance) => Promise<void>,
  environment?: NodeJS.ProcessEnv,
) {
  const child = spawn(
    resolve("bin/qisheng-e2e.exe"),
    ["serve", "--profile", "headless", "--data-dir", dataDir],
    {
      cwd: directory,
      env: { ...process.env, ...environment },
      stdio: ["ignore", "ignore", "pipe"],
      windowsHide: true,
    },
  );
  const closed = new Promise<void>((done) => child.once("close", () => done()));
  let logs = "";
  let startupError: Error | undefined;
  child.on("error", (error) => {
    startupError = error;
  });
  child.stderr.setEncoding("utf8").on("data", (chunk: string) => {
    logs += chunk;
  });
  const accessLog = () =>
    logs
      .split("\n")
      .filter((line) => line.includes('msg="HTTP 请求已结束"'))
      .join("\n");
  collectFailureArtifact("console-access.log", accessLog);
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
    await use({
      url: await Promise.race([ready, failed]),
      dataDir,
      stderr: () => logs,
      accessLog,
    });
  } finally {
    child.kill();
    await closed;
  }
}

export async function throttlePage(
  page: Page,
  rate = Number(process.env.QISHENG_E2E_CPU_RATE ?? 1),
) {
  if (rate === 1) return;
  if (!Number.isFinite(rate) || rate < 1) {
    throw new Error("CPU 降速倍率必须大于或等于 1");
  }
  const session = await page.context().newCDPSession(page);
  await session.send("Emulation.setCPUThrottlingRate", { rate });
}

export const browserTest = base.extend<{
  cpuRate: number;
  failureDiagnostics: FailureArtifacts | undefined;
}>({
  failureDiagnostics: [
    async ({}, use, testInfo) => {
      if (process.env.CI !== "true") {
        await use(undefined);
        return;
      }
      const artifacts: FailureArtifacts = new Map();
      failureArtifacts.set(testInfo, artifacts);
      await use(artifacts);
      if (testInfo.status === testInfo.expectedStatus) return;
      let index = 0;
      for (const [read, filename] of artifacts) {
        const content = read();
        if (!content) continue;
        const name = filename.slice(0, filename.lastIndexOf("."));
        const path = testInfo.outputPath(`${index++}-${filename}`);
        await mkdir(testInfo.outputDir, { recursive: true });
        await writeFile(path, content, "utf8");
        try {
          await testInfo.attach(name, { path, contentType: "text/plain" });
        } finally {
          await rm(path, { force: true });
        }
      }
    },
    { auto: true },
  ],
  cpuRate: [Number(process.env.QISHENG_E2E_CPU_RATE ?? 1), { option: true }],
  page: async ({ page, cpuRate }, use) => {
    await throttlePage(page, cpuRate);
    await use(page);
  },
});

export const test = browserTest.extend<
  object,
  { instance: ConsoleInstance; consoleOptions: ConsoleOptions }
>({
  consoleOptions: [{}, { option: true, scope: "worker" }],
  instance: [
    async ({ consoleOptions }, use) => withConsole(use, consoleOptions),
    { scope: "worker" },
  ],
  baseURL: async ({ instance, failureDiagnostics }, use) => {
    failureDiagnostics?.set(instance.accessLog, "console-access.log");
    await use(instance.url);
  },
});
