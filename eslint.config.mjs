import { posix, relative, sep } from "node:path";
import tseslint from "typescript-eslint";

const pluginSource = /^plugins\/([^/]+)\/web\//;
const frameworkPackages = new Set([
  "react",
  "react-dom",
  "react-router",
  "@tanstack/react-query",
  "antd",
  "@ant-design/icons",
  "@bufbuild/protobuf",
]);

const boundaries = {
  meta: {
    schema: [],
    messages: {
      forbidden:
        "插件前端只能导入自己的前端文件、ui-sdk 公开入口、自己的生成类型、公共生成类型及约定的前端框架依赖。",
      dynamic: "插件前端的导入必须使用可静态检查的字符串路径。",
    },
  },
  create(context) {
    const file = relative(context.cwd, context.filename).split(sep).join("/");
    const plugin = file.match(pluginSource)?.[1];
    if (!plugin) return {};

    function checkImport(source) {
      if (!source) return;
      const specifier = source.value;
      if (typeof specifier !== "string") {
        context.report({ node: source, messageId: "dynamic" });
        return;
      }

      const [scope, name] = specifier.split("/");
      const packageName = scope.startsWith("@")
        ? [scope, name].join("/")
        : scope;
      const generated = /^@qisheng\/proto\/([^/]+)\/v1\/[^/]+$/.exec(specifier);
      const target = posix.normalize(
        posix.join(posix.dirname(file), specifier),
      );
      const ownFile =
        (specifier.startsWith("./") || specifier.startsWith("../")) &&
        target.startsWith(`plugins/${plugin}/web/`);

      if (
        ownFile ||
        (specifier === "vitest" && file.endsWith(".test.ts")) ||
        specifier === "@qisheng/ui-sdk" ||
        specifier === "@qisheng/ui-sdk/motion.css" ||
        frameworkPackages.has(packageName) ||
        (plugin === "shell" && specifier === "react-is") ||
        (file === "plugins/shell/web/src/login.api.ts" &&
          specifier === "@qisheng/proto/auth/v1/login_pb") ||
        (plugin === "conversations" &&
          (specifier === "@ant-design/x" ||
            specifier === "@ant-design/x-markdown" ||
            specifier ===
              "@ant-design/x-markdown/es/XMarkdown/index.css?inline")) ||
        (generated && (generated[1] === plugin || generated[1] === "common"))
      ) {
        return;
      }
      context.report({ node: source, messageId: "forbidden" });
    }

    return {
      ImportDeclaration: (node) => checkImport(node.source),
      ExportNamedDeclaration: (node) => checkImport(node.source),
      ExportAllDeclaration: (node) => checkImport(node.source),
      ImportExpression: (node) => checkImport(node.source),
      TSImportType: (node) => checkImport(node.source),
      TSExternalModuleReference: (node) => checkImport(node.expression),
      "CallExpression[callee.name='require']": (node) =>
        context.report({ node, messageId: "dynamic" }),
    };
  },
};

export default [
  { ignores: ["gen/ts/proto/", "plugins/*/site/dist/", "test-results/"] },
  ...tseslint.configs.recommended,
  {
    files: ["plugins/*/web/**/*.{ts,tsx,js,jsx,mts,mjs,cts,cjs}"],
    ignores: ["plugins/*/web/vite{,.dev}.config.{ts,js,mts,mjs,cts,cjs}"],
    plugins: { "module-boundaries": { rules: { imports: boundaries } } },
    rules: { "module-boundaries/imports": "error" },
  },
];
