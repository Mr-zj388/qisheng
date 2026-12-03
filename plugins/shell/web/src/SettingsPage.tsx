import { useState } from "react";
import { Card, Radio } from "antd";
import { useOutletContext } from "react-router";
import type { ThemePreference } from "@qisheng/ui-sdk";
import type { ThemeSettings } from "./ShellLayout";

const THEME_OPTIONS: { label: string; value: ThemePreference }[] = [
  { label: "跟随系统", value: "system" },
  { label: "浅色", value: "light" },
  { label: "深色", value: "dark" },
];

export function SettingsPage() {
  const { preference, setPreference } = useOutletContext<ThemeSettings>();
  const [saveFailed, setSaveFailed] = useState(false);
  return (
    <>
      <h1 className="shell__heading">设置</h1>
      <Card title="主题" className="shell__settings" variant="outlined">
        <Radio.Group
          name="theme"
          aria-label="主题"
          options={THEME_OPTIONS}
          value={preference}
          onChange={(event) => {
            const option = THEME_OPTIONS.find(
              ({ value }) => value === event.target.value,
            );
            if (!option) return;
            try {
              setPreference(option.value);
              setSaveFailed(false);
            } catch {
              setSaveFailed(true);
            }
          }}
        />
        {saveFailed && <p role="alert">浏览器无法保存主题设置。</p>}
      </Card>
    </>
  );
}
