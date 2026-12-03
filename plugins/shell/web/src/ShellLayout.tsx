import { useState } from "react";
import { NavLink, Outlet } from "react-router";
import { AppThemeProvider } from "@qisheng/ui-sdk";
import type { ThemePreference } from "@qisheng/ui-sdk";

const THEME_PREFERENCE_KEY = "qisheng.theme";

function readThemePreference(): ThemePreference {
  try {
    const value = localStorage.getItem(THEME_PREFERENCE_KEY);
    if (value === "light" || value === "dark") return value;
  } catch {
    // 浏览器禁用本地存储时仍可打开工作台。
  }
  return "system";
}

export interface ThemeSettings {
  preference: ThemePreference;
  setPreference: (preference: ThemePreference) => void;
}

export function ShellLayout() {
  const [preference, setPreference] = useState(readThemePreference);
  // Chrome 会隐藏 nonce 属性值，使用 HTMLElement.nonce 读取。
  const nonce =
    document.querySelector<HTMLMetaElement>('meta[property="csp-nonce"]')
      ?.nonce ?? "";

  const settings: ThemeSettings = {
    preference,
    setPreference(next) {
      localStorage.setItem(THEME_PREFERENCE_KEY, next);
      setPreference(next);
    },
  };

  return (
    <AppThemeProvider nonce={nonce} preference={preference}>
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
