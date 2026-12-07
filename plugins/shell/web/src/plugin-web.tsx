import { fromJson, type JsonValue } from "@bufbuild/protobuf";
import {
  WebContributionsSchema,
  type WebContributions,
} from "@qisheng/proto/shell/v1/web_contributions_pb";
import { useEffect, useState, type ComponentType } from "react";
import { isValidElementType } from "react-is";
import {
  matchRoutes,
  type PatchRoutesOnNavigationFunction,
  type RouteObject,
} from "react-router";

export type PluginNavigationItem =
  WebContributions["plugins"][string]["navigation"][number];

export interface PluginSettingsContribution {
  key: string;
  label: string;
  load: () => Promise<{ default: ComponentType }>;
}

function createPluginComponentLoader(pluginId: string, entry: string) {
  let module: Promise<Record<string, unknown>> | undefined;
  let failures = 0;

  return async (exportName: string): Promise<ComponentType> => {
    if (entry === "") throw new Error(`插件 ${pluginId} 的前端未构建`);
    if (!module) {
      // 浏览器会记住失败的模块 URL。重试时只替换同一插件入口的查询串。
      const specifier =
        failures === 0
          ? `@qisheng/plugin-${pluginId}`
          : `${entry}?retry=${failures}`;
      // 模块名及重试入口均来自服务端已校验的清单。
      // eslint-disable-next-line module-boundaries/imports
      module = import(/* @vite-ignore */ specifier).catch((error: unknown) => {
        module = undefined;
        failures += 1;
        throw error;
      });
    }
    const component = (await module)[exportName];
    if (
      (typeof component !== "function" && typeof component !== "object") ||
      !isValidElementType(component)
    ) {
      throw new Error(
        `插件 ${pluginId} 的导出 ${exportName} 不是有效的 React 组件`,
      );
    }
    return component;
  };
}

async function loadPluginPage(
  entry: string,
  load: () => Promise<ComponentType>,
  pageSignal: AbortSignal,
) {
  try {
    return await load();
  } catch (error) {
    if (!(error instanceof TypeError)) throw error;
    // 导入失败后探测同源入口，避免在插件启动期间重复导入失败的模块。
    const signal = AbortSignal.any([pageSignal, AbortSignal.timeout(10_000)]);
    while (!signal.aborted) {
      const response = await fetch(entry, {
        method: "HEAD",
        cache: "no-store",
        signal,
      });
      // 即使第一次探测已经成功，原导入也可能早于插件就绪。
      if (response.ok) return load();
      if (response.status !== 503) throw error;
      await new Promise<void>((resolve) => setTimeout(resolve, 250));
    }
    throw error;
  }
}

function PluginPage({
  label,
  load,
}: {
  label?: string;
  load: (signal: AbortSignal) => Promise<ComponentType>;
}) {
  const [result, setResult] = useState<
    { Content: ComponentType } | { error: unknown }
  >();
  useEffect(() => {
    const controller = new AbortController();
    void load(controller.signal).then(
      (Content) => {
        if (!controller.signal.aborted) setResult({ Content });
      },
      (error: unknown) => {
        if (!controller.signal.aborted) setResult({ error });
      },
    );
    return () => controller.abort();
  }, [load]);
  if (result) {
    if ("error" in result) throw result.error;
    return <result.Content />;
  }
  return (
    <>
      {label && <h1 className="shell__heading">{label}</h1>}
      <p role="status">正在加载插件页面…</p>
    </>
  );
}

export function createPluginWeb() {
  const json: JsonValue = JSON.parse(
    document.getElementById("plugin-web")?.textContent ?? "{}",
  );
  const { homeRoute, plugins } = fromJson(WebContributionsSchema, json);
  const contributions = Object.keys(plugins)
    .sort()
    .map((pluginId) => {
      const web = plugins[pluginId];
      return {
        pluginId,
        web,
        loadComponent: createPluginComponentLoader(pluginId, web.entry),
      };
    });
  const navigation = contributions.flatMap(({ web }) => web.navigation);
  const routes: RouteObject[] = contributions.map(
    ({ pluginId, web, loadComponent }) => ({
      id: `plugin:${pluginId}`,
      children: web.pages.map(({ route, exportName }) => ({
        id: route,
        path: route,
        caseSensitive: true,
        ErrorBoundary: () => (
          <p role="alert">无法加载插件页面。请检查插件状态后重试。</p>
        ),
        element: web.entry ? (
          <PluginPage
            key={`${pluginId}/${exportName}`}
            label={
              web.navigation.find(
                (item) =>
                  item.route === route || route.startsWith(item.route + "/"),
              )?.label
            }
            load={(signal) =>
              loadPluginPage(web.entry, () => loadComponent(exportName), signal)
            }
          />
        ) : (
          <p role="status">插件前端未构建。</p>
        ),
      })),
    }),
  );
  const settings: PluginSettingsContribution[] = contributions.flatMap(
    ({ pluginId, web, loadComponent }) =>
      web.settings.map(({ id, label, exportName }) => ({
        key: `${pluginId}/${id}`,
        label,
        load: async () => ({ default: await loadComponent(exportName) }),
      })),
  );

  const patchRoutesOnNavigation: PatchRoutesOnNavigationFunction = ({
    path,
    patch,
  }) => {
    const matches = matchRoutes(routes, path);
    // 一次补入该插件的路由，保留同一插件内的匹配优先级和声明顺序。
    if (matches) patch("shell", [matches[0].route]);
  };
  return { homeRoute, navigation, settings, patchRoutesOnNavigation };
}
