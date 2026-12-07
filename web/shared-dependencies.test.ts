import { globSync, readFileSync } from "node:fs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { expect, test } from "vitest";
import { sharedModules } from "./shared-modules.ts";

const dependencyFields = [
  "dependencies",
  "devDependencies",
  "peerDependencies",
  "optionalDependencies",
] as const;
type PackageManifest = Partial<
  Record<(typeof dependencyFields)[number], Record<string, string>>
>;

// import map 中的子路径与其所属的 npm 包使用同一个版本。
const catalogPackages = new Set([
  ...Object.keys(sharedModules).map((module) =>
    module
      .split("/")
      .slice(0, module.startsWith("@") ? 2 : 1)
      .join("/"),
  ),
  "@types/react",
  "@types/react-dom",
]);

function catalogViolations(manifest: PackageManifest) {
  return dependencyFields.flatMap((field) =>
    Object.entries(manifest[field] ?? {})
      .filter(
        ([name, specifier]) =>
          catalogPackages.has(name) && specifier !== "catalog:",
      )
      .map(
        ([name, specifier]) =>
          `${field}.${name} 使用 ${specifier}，应使用 catalog:`,
      ),
  );
}

test("拒绝写死共享模块和类型包版本，允许插件专用依赖指定版本", () => {
  expect(
    catalogViolations({
      dependencies: { "react-dom": "^1.2.3", "@ant-design/x": "1.2.3" },
      devDependencies: {
        "@types/react": "1.2.3",
        "@types/react-dom": "catalog:",
      },
      peerDependencies: {
        "@bufbuild/protobuf": "1.2.3",
        "react-router": "catalog:",
      },
      optionalDependencies: { "@ant-design/icons": "1.2.3" },
    }),
  ).toEqual([
    "dependencies.react-dom 使用 ^1.2.3，应使用 catalog:",
    "devDependencies.@types/react 使用 1.2.3，应使用 catalog:",
    "peerDependencies.@bufbuild/protobuf 使用 1.2.3，应使用 catalog:",
    "optionalDependencies.@ant-design/icons 使用 1.2.3，应使用 catalog:",
  ]);
});

const root = fileURLToPath(new URL("../", import.meta.url));
const pluginManifests = globSync("plugins/*/web/package.json", { cwd: root });

test.each([
  ...pluginManifests,
  "package.json",
  "web/packages/ui-sdk/package.json",
  "gen/ts/package.json",
])("%s 的共享依赖使用 catalog", (path) => {
  const manifest: PackageManifest = JSON.parse(
    readFileSync(resolve(root, path), "utf8"),
  );
  expect(catalogViolations(manifest)).toEqual([]);
});
