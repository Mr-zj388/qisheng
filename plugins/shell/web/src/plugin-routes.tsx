import { fromJson, type JsonValue } from "@bufbuild/protobuf";
import {
  WebContributionsSchema,
  type WebContributions,
} from "@qisheng/proto/shell/v1/web_contributions_pb";
import type { ComponentType } from "react";
import { matchPath, type PatchRoutesOnNavigationFunction } from "react-router";

export type PluginNavigationItem =
  WebContributions["plugins"][string]["navigation"][number];

export function createPluginRoutes() {
  const json: JsonValue = JSON.parse(
    document.getElementById("plugin-web")?.textContent ?? "{}",
  );
  const { plugins } = fromJson(WebContributionsSchema, json);
  const navigation = Object.values(plugins).flatMap((web) => web.navigation);
  const pages = Object.entries(plugins).flatMap(([id, web]) =>
    web.pages.map((page) => ({ id, ready: web.entry !== "", page })),
  );

  const patchRoutesOnNavigation: PatchRoutesOnNavigationFunction = ({
    path,
    patch,
  }) => {
    const match = pages.find(({ page }) =>
      matchPath({ path: page.route, caseSensitive: true }, path),
    );
    if (!match) return;
    const { id, ready, page } = match;
    patch("shell", [
      {
        id: page.route,
        path: page.route,
        caseSensitive: true,
        ErrorBoundary: () => (
          <p role="alert">无法加载插件页面。请检查插件状态后重试。</p>
        ),
        lazy: async () => {
          if (!ready)
            return { Component: () => <p role="status">插件前端未构建。</p> };
          // 模块名由已校验的插件 ID 生成，只能解析到服务端写入的 import map。
          const module: Record<string, ComponentType | undefined> =
            // eslint-disable-next-line module-boundaries/imports
            await import(/* @vite-ignore */ `@qisheng/plugin-${id}`);
          const component = module[page.exportName];
          if (typeof component !== "function") {
            throw new Error(`插件 ${id} 缺少页面导出 ${page.exportName}`);
          }
          return { Component: component };
        },
      },
    ]);
  };
  return { navigation, patchRoutesOnNavigation };
}
