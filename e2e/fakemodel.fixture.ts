import { spawn } from "node:child_process";
import { writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { expect, type APIRequestContext } from "@playwright/test";
import {
  browserTest,
  withConsole,
  type ConsoleInstance,
} from "./console.fixture";

interface FakeModel {
  baseUrl: string;
  requests: (purpose?: "title" | "compaction") => Promise<unknown[]>;
  register: (request: APIRequestContext, preset?: string) => Promise<void>;
  release: (name: string) => Promise<void>;
}

export const test = browserTest.extend<{
  instance: ConsoleInstance;
  modelScript: {
    models?: [string, ...string[]];
    responses: unknown[];
    titleResponses?: unknown[];
    compactionResponses?: unknown[];
  };
  fakeModel: FakeModel;
}>({
  // 首次登记的模型是默认模型，每个剧本使用独立的数据目录。
  instance: async ({}, use) => withConsole(use),
  baseURL: async ({ instance }, use) => {
    await use(instance.url);
  },
  modelScript: [{ responses: [] }, { option: true }],
  fakeModel: async ({ instance, modelScript }, use, testInfo) => {
    const script = join(instance.dataDir, "conversation-model.json");
    const models = modelScript.models ?? ["browser-model"];
    await writeFile(script, JSON.stringify({ ...modelScript, models }), "utf8");
    const child = spawn(
      resolve("bin/fakemodel-e2e.exe"),
      ["--script", script, "--control"],
      { windowsHide: true, stdio: ["ignore", "pipe", "pipe"] },
    );
    const exited = new Promise<void>((done) =>
      child.once("close", () => done()),
    );
    let address = "";
    let diagnostics = "";
    child.stdout
      .setEncoding("utf8")
      .on("data", (chunk: string) => (address += chunk));
    child.stderr
      .setEncoding("utf8")
      .on("data", (chunk: string) => (diagnostics += chunk));
    child.on("error", (error) => (diagnostics += error.message));
    try {
      await expect
        .poll(() => address.trim(), { message: "等待假模型服务公布端口" })
        .toMatch(/^127\.0\.0\.1:\d+$/);
      const baseUrl = "http://" + address.trim();
      await use({
        baseUrl,
        async requests(purpose) {
          const query = purpose ? "?purpose=" + purpose : "";
          const response = await fetch(
            baseUrl + "/__fakemodel/requests" + query,
          );
          expect(response.ok).toBeTruthy();
          return response.json();
        },
        async register(request, preset) {
          await expect
            .poll(async () => {
              const response = await request.get("/api/models/providers");
              const status = response.status();
              await response.dispose();
              return status;
            })
            .toBe(200);
          const registration = await request.post("/api/models/providers", {
            data: {
              name: "浏览器假模型",
              modelId: models[0],
              preset,
              apiKey: "browser-fake-key",
              protocol: "MODEL_PROTOCOL_CHAT_COMPLETIONS",
              baseUrl,
            },
          });
          expect(registration.status()).toBe(201);
          expect(await registration.text()).not.toContain("browser-fake-key");
        },
        async release(name) {
          const response = await fetch(
            baseUrl + "/__fakemodel/gates/" + name + "/release",
            { method: "POST" },
          );
          expect(response.status).toBe(204);
        },
      });
    } finally {
      child.kill();
      await exited;
      if (diagnostics) {
        await testInfo.attach("假模型服务诊断", {
          body: diagnostics,
          contentType: "text/plain",
        });
      }
    }
  },
});
