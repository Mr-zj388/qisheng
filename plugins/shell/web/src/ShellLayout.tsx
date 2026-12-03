import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { NavLink, Outlet } from "react-router";
import { AppThemeProvider } from "@qisheng/ui-sdk";
import type { ThemePreference } from "@qisheng/ui-sdk";
import { getThemePreference, updateThemePreference } from "./theme.api";

const THEME_QUERY_KEY = ["shell", "theme-preference"];

export interface ThemeSettings {
  preference: ThemePreference;
  isPending: boolean;
  loadFailed: boolean;
  saveFailed: boolean;
  setPreference: (preference: ThemePreference) => void;
}

export function ShellLayout() {
  const queryClient = useQueryClient();
  const load = useQuery({
    queryKey: THEME_QUERY_KEY,
    queryFn: ({ signal }) => getThemePreference(signal),
  });
  const save = useMutation({
    mutationFn: updateThemePreference,
    onSuccess: async (_, preference) => {
      await queryClient.cancelQueries({ queryKey: THEME_QUERY_KEY });
      queryClient.setQueryData(THEME_QUERY_KEY, preference);
    },
  });
  // Chrome 会隐藏 nonce 属性值，使用 HTMLElement.nonce 读取。
  const nonce =
    document.querySelector<HTMLMetaElement>('meta[property="csp-nonce"]')
      ?.nonce ?? "";

  const settings: ThemeSettings = {
    preference: load.data ?? "system",
    isPending: load.isPending || save.isPending,
    loadFailed: load.isError,
    saveFailed: save.isError,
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
            <NavLink to="/settings">设置</NavLink>
          </nav>
        </aside>
        <main className="shell__main">
          <Outlet context={settings} />
        </main>
      </div>
    </AppThemeProvider>
  );
}

export function WorkspacePage() {
  return <h1 className="shell__heading">工作台</h1>;
}
