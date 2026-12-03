import { ConfigProvider, theme } from "antd";
import type { ThemeConfig } from "antd";
import { useSyncExternalStore } from "react";
import type { PropsWithChildren } from "react";
import "./theme.css";

export type ThemePreference = "system" | "light" | "dark";

const DARK_MEDIA_QUERY = "(prefers-color-scheme: dark)";
const THEME_TOKENS: ThemeConfig["token"] = {
  fontFamily: '"Microsoft YaHei UI", "Microsoft YaHei", system-ui, sans-serif',
  motionDurationFast: "var(--motion-duration-fast)",
  motionDurationMid: "var(--motion-duration-normal)",
  motionDurationSlow: "var(--motion-duration-slow)",
  motionEaseOut: "var(--motion-ease-out)",
  motionEaseOutCirc: "var(--motion-ease-out)",
  motionEaseOutBack: "var(--motion-ease-out)",
  motionEaseInBack: "var(--motion-ease-in)",
  motionEaseInOut: "var(--motion-ease-in-out)",
  motionEaseInOutCirc: "var(--motion-ease-in-out)",
  motionEaseInQuint: "var(--motion-ease-in)",
  motionEaseOutQuint: "var(--motion-ease-out)",
};
const LIGHT_THEME = { algorithm: theme.defaultAlgorithm, token: THEME_TOKENS };
const DARK_THEME = { algorithm: theme.darkAlgorithm, token: THEME_TOKENS };

function subscribeToSystemTheme(onChange: () => void) {
  const media = window.matchMedia(DARK_MEDIA_QUERY);
  media.addEventListener("change", onChange);
  return () => media.removeEventListener("change", onChange);
}

/** 将 Ant Design、原生控件及应用样式同步到同一主题，并给组件样式传递页面 nonce。 */
export function AppThemeProvider({
  children,
  nonce,
  preference = "system",
}: PropsWithChildren<{ nonce: string; preference?: ThemePreference }>) {
  const systemDark = useSyncExternalStore(
    subscribeToSystemTheme,
    () => window.matchMedia(DARK_MEDIA_QUERY).matches,
    () => false,
  );
  const isDark =
    preference === "dark" || (preference === "system" && systemDark);
  return (
    <ConfigProvider csp={{ nonce }} theme={isDark ? DARK_THEME : LIGHT_THEME}>
      <div className="app-theme" data-color-scheme={isDark ? "dark" : "light"}>
        {children}
      </div>
    </ConfigProvider>
  );
}
