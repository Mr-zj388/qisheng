import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Navigate, NavLink, Outlet, useOutletContext } from "react-router";
import { ClientKind } from "@qisheng/proto/common/v1/requester_pb";
import {
  ApiError,
  AppThemeProvider,
  ExternalLinkClientContext,
} from "@qisheng/ui-sdk";
import type { ThemePreference } from "@qisheng/ui-sdk";
import { getThemePreference, updateThemePreference } from "./theme.api";
import type { PluginNavigationItem } from "./plugin-web";

const THEME_QUERY_KEY = ["shell", "theme-preference"];

export interface ShellSettings {
  canAccessPlugins: boolean;
  preference: ThemePreference;
  isPending: boolean;
  loadFailed: boolean;
  saveFailed: boolean;
  setPreference: (preference: ThemePreference) => void;
}

export function ShellLayout({
  loginFailed,
  navigation,
}: {
  loginFailed: boolean;
  navigation: PluginNavigationItem[];
}) {
  const [lastSession, setLastSession] = useState<
    "unchecked" | "verified" | "required"
  >("unchecked");
  const queryClient = useQueryClient();
  const load = useQuery({
    queryKey: THEME_QUERY_KEY,
    queryFn: ({ signal }) => getThemePreference(signal),
    retry: (count, error) =>
      !(error instanceof ApiError && error.status === 401) && count < 3,
  });
  const save = useMutation({
    mutationFn: updateThemePreference,
    onSuccess: async (_, preference) => {
      await queryClient.cancelQueries({ queryKey: THEME_QUERY_KEY });
      queryClient.setQueryData<Awaited<ReturnType<typeof getThemePreference>>>(
        THEME_QUERY_KEY,
        (current) => current && { ...current, preference },
      );
    },
  });
  // Chrome 会隐藏 nonce 属性值，使用 HTMLElement.nonce 读取。
  const nonce =
    document.querySelector<HTMLMetaElement>('meta[property="csp-nonce"]')
      ?.nonce ?? "";

  const sessionRejected = [load.error, save.error].some(
    (error) => error instanceof ApiError && error.status === 401,
  );
  // 主题服务暂时不可用时，沿用最近一次明确的会话判定。
  let session = lastSession;
  if (sessionRejected) session = "required";
  else if (load.isSuccess) session = "verified";
  if (session !== lastSession) setLastSession(session);

  const loginRequired = session === "required";
  const client = loginRequired ? undefined : load.data?.client;
  const settings: ShellSettings = {
    canAccessPlugins: session === "verified",
    preference: loginRequired ? "system" : (load.data?.preference ?? "system"),
    isPending: loginRequired || load.isPending || save.isPending,
    loadFailed: load.isError && !loginRequired,
    saveFailed: save.isError && !loginRequired,
    setPreference: save.mutate,
  };

  return (
    <AppThemeProvider nonce={nonce} preference={settings.preference}>
      <div className="shell">
        <aside className="shell__sidebar">
          <div className="shell__brand">奇胜</div>
          <nav aria-label="工作台导航" className="shell__navigation">
            <NavLink to="/" end>
              工作台
            </NavLink>
            {settings.canAccessPlugins &&
              navigation.map(({ route, label }) => (
                <NavLink key={route} to={route} caseSensitive end>
                  {label}
                </NavLink>
              ))}
            <NavLink to="/settings">设置</NavLink>
          </nav>
        </aside>
        <main className="shell__main">
          {loginFailed && <p role="alert">登录失败，登录链接可能已失效。</p>}
          {(loginRequired || loginFailed) && (
            <p role="status">
              请运行 <code>qisheng open</code> 或从桌面版打开奇胜。
            </p>
          )}
          <ExternalLinkClientContext.Provider
            value={
              client === ClientKind.DESKTOP
                ? "desktop"
                : client === ClientKind.BROWSER
                  ? "browser"
                  : "unknown"
            }
          >
            <Outlet context={settings} />
          </ExternalLinkClientContext.Provider>
        </main>
      </div>
    </AppThemeProvider>
  );
}

export function WorkspacePage({ homeRoute }: { homeRoute?: string }) {
  const { canAccessPlugins } = useOutletContext<ShellSettings>();
  if (homeRoute && canAccessPlugins) return <Navigate to={homeRoute} replace />;
  return <h1 className="shell__heading">工作台</h1>;
}
