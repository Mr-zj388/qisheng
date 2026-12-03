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
  const { preference, isPending, loadFailed, saveFailed, setPreference } =
    useOutletContext<ThemeSettings>();
  return (
    <>
      <h1 className="shell__heading">设置</h1>
      <Card title="主题" className="shell__settings" variant="outlined">
        <Radio.Group
          name="theme"
          aria-label="主题"
          options={THEME_OPTIONS}
          value={preference}
          disabled={isPending}
          onChange={(event) => {
            const option = THEME_OPTIONS.find(
              ({ value }) => value === event.target.value,
            );
            if (option) setPreference(option.value);
          }}
        />
        {loadFailed && <p role="alert">无法读取主题设置。</p>}
        {saveFailed && <p role="alert">无法保存主题设置。</p>}
      </Card>
    </>
  );
}
