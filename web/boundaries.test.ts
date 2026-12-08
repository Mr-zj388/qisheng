import { ESLint } from "eslint";
import { describe, expect, test } from "vitest";

const eslint = new ESLint();
const filePath = "plugins/shell/web/src/BoundaryProbe.ts";

describe("插件前端依赖边界", () => {
  test.each([
    'import "@qisheng/plugin-system";',
    'import "vitest";',
    'import "@ant-design/x";',
    'import "@ant-design/x-markdown";',
    'export * from "../../../system/web/src/index";',
    'import("@qisheng/ui-sdk/src/http-client");',
    'import "@qisheng/proto/kernel/v1/plugin_pb";',
    'import "@qisheng/proto/auth/v1/login_pb";',
    'export type Probe = import("@qisheng/proto/storage/v1/storage_pb").GetStorageRequest;',
    'import "@qisheng/proto/common/v1/../../kernel/v1/plugin_pb";',
    "import(String(1));",
  ])("拒绝 %s", async (code) => {
    const [result] = await eslint.lintText(code, { filePath });
    expect(result.messages).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          ruleId: "module-boundaries/imports",
          severity: 2,
          message: expect.stringMatching(/插件前端/),
        }),
      ]),
    );
  });

  test("允许同插件文件、SDK 公开入口、公共及自有生成类型和框架", async () => {
    const [result] = await eslint.lintText(
      `
      import "react";
      import "react-dom/client";
      import "@qisheng/ui-sdk";
      import "@qisheng/ui-sdk/motion.css";
      export * from "./local";
      export * from "@qisheng/proto/common/v1/requester_pb";
      import("@qisheng/proto/shell/v1/preferences_pb");
      `,
      { filePath },
    );
    expect(result.messages).toEqual([]);
  });

  test("包根目录的业务入口也受约束", async () => {
    const [result] = await eslint.lintText('import "@qisheng/plugin-system";', {
      filePath: "plugins/shell/web/BoundaryProbe.ts",
    });
    expect(result.messages[0]?.ruleId).toBe("module-boundaries/imports");
  });

  test("插件管理前端受同一内核契约导入限制", async () => {
    const [result] = await eslint.lintText(
      'import "@qisheng/proto/kernel/v1/plugin_pb";',
      { filePath: "plugins/system/web/src/BoundaryProbe.ts" },
    );
    expect(result.messages).toMatchObject([
      { ruleId: "module-boundaries/imports", severity: 2 },
    ]);
  });

  test("外壳登录入口也禁止直接导入 auth 契约", async () => {
    const [result] = await eslint.lintText(
      'import "@qisheng/proto/auth/v1/login_pb";',
      { filePath: "plugins/shell/web/src/login.api.ts" },
    );
    expect(result.messages).toMatchObject([
      { ruleId: "module-boundaries/imports", severity: 2, line: 1 },
    ]);
  });

  test("测试文件可导入 Vitest，仍受插件依赖边界约束", async () => {
    const [result] = await eslint.lintText(
      'import "vitest";\nimport "@qisheng/plugin-system";',
      { filePath: "plugins/shell/web/src/BoundaryProbe.test.ts" },
    );
    expect(result.messages).toMatchObject([
      { ruleId: "module-boundaries/imports", severity: 2, line: 2 },
    ]);
  });

  test("允许会话插件在自己的包内接入 Ant Design X", async () => {
    const [result] = await eslint.lintText(
      `
      import "@ant-design/x";
      import "@ant-design/x-markdown";
      import "@ant-design/x-markdown/es/XMarkdown/index.css?inline";
      `,
      { filePath: "plugins/conversations/web/src/BoundaryProbe.ts" },
    );
    expect(result.messages).toEqual([]);
  });
});
