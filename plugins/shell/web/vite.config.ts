import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { defineConfig, type Plugin } from "vite";
import { sharedModules } from "../../../web/shared-modules.ts";

const base = "/plugins/shell/";

// CommonJS 入口逐项声明可供插件导入的名字。
const commonJSExports: Record<string, string> = {
  react:
    "default, Activity, Children, Component, Fragment, Profiler, PureComponent, StrictMode, Suspense, ViewTransition, act, addTransitionType, cache, cacheSignal, cloneElement, createContext, createElement, createRef, forwardRef, isValidElement, lazy, memo, startTransition, use, useActionState, useCallback, useContext, useDebugValue, useDeferredValue, useEffect, useEffectEvent, useId, useImperativeHandle, useInsertionEffect, useLayoutEffect, useMemo, useOptimistic, useReducer, useRef, useState, useSyncExternalStore, useTransition, version",
  "react/jsx-runtime": "Fragment, jsx, jsxs",
  "react-dom":
    "default, createPortal, flushSync, preconnect, prefetchDNS, preinit, preinitModule, preload, preloadModule, requestFormReset, unstable_batchedUpdates, useFormState, useFormStatus, version",
  "react-dom/client": "createRoot, hydrateRoot, version",
};

const virtualPrefix = "virtual:qisheng-shared:";
const entries = Object.entries(sharedModules);

function sharedModuleEntries(): Plugin {
  return {
    name: "qisheng-shared-modules",
    apply: "build",
    resolveId(id) {
      if (id.startsWith(virtualPrefix)) return "\0" + id;
    },
    load(id) {
      const prefix = "\0" + virtualPrefix;
      if (!id.startsWith(prefix)) return;
      const module = id.slice(prefix.length);
      const exports = commonJSExports[module];
      // 保留入口签名，让打包器把 ESM 依赖的公开导出列在入口文件里。
      return exports
        ? `export { ${exports} } from ${JSON.stringify(module)};`
        : `export * from ${JSON.stringify(module)};`;
    },
    generateBundle(_, bundle) {
      const imports: Record<string, string> = {};
      const files = Object.values(bundle);
      for (const [module] of entries) {
        const entry = files.find(
          (file) =>
            file.type === "chunk" &&
            file.isEntry &&
            file.facadeModuleId === "\0" + virtualPrefix + module,
        );
        if (!entry) this.error(`没有生成共享模块入口 ${module}`);
        imports[module] = base + entry.fileName;
      }
      this.emitFile({
        type: "asset",
        fileName: "shared-modules.json",
        source: JSON.stringify({ imports }),
      });
    },
  };
}

export default defineConfig({
  base,
  html: { cspNonce: "{{.Nonce}}" },
  plugins: [sharedModuleEntries()],
  // 入口和资源一同替换，未构建提示保留在 dist 外。
  build: {
    outDir: "../site/dist",
    emptyOutDir: true,
    rolldownOptions: {
      input: {
        main: resolve(
          fileURLToPath(new URL(".", import.meta.url)),
          "index.html",
        ),
        ...Object.fromEntries(
          entries.map(([module, name]) => [name, virtualPrefix + module]),
        ),
      },
      preserveEntrySignatures: "strict",
      onLog(level, log, handler) {
        // 依赖用 use client 标记服务端组件边界，纯浏览器入口无需保留该指令。
        if (
          log.code === "MODULE_LEVEL_DIRECTIVE" &&
          log.message.includes('"use client"')
        )
          return;
        handler(level, log);
      },
      output: {
        codeSplitting: {
          groups: [
            {
              name: "react",
              test: /[\\/]node_modules[\\/](react|react-dom|scheduler)[\\/]/,
            },
          ],
        },
      },
    },
  },
});
