import { Button, Card, Radio } from "antd";
import { Component, lazy, Suspense } from "react";
import { useOutletContext } from "react-router";
import type { ThemePreference } from "@qisheng/ui-sdk";
import type { ShellSettings } from "./ShellLayout";
import type { PluginSettingsContribution } from "./plugin-web";

const THEME_OPTIONS: { label: string; value: ThemePreference }[] = [
  { label: "跟随系统", value: "system" },
  { label: "浅色", value: "light" },
  { label: "深色", value: "dark" },
];

export function SettingsPage({
  sections,
}: {
  sections: PluginSettingsContribution[];
}) {
  const {
    canAccessPlugins,
    preference,
    isPending,
    loadFailed,
    saveFailed,
    setPreference,
  } = useOutletContext<ShellSettings>();
  return (
    <>
      <h1 className="shell__heading">设置</h1>
      <div className="shell__settings">
        <Card
          title={<h2 className="shell__settings-title">主题</h2>}
          variant="outlined"
        >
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
        {canAccessPlugins &&
          sections.map((section) => (
            <PluginSettingsSection key={section.key} section={section} />
          ))}
      </div>
    </>
  );
}

class PluginSettingsSection extends Component<{
  section: PluginSettingsContribution;
}> {
  state = { failed: false, Content: lazy(this.props.section.load) };

  static getDerivedStateFromError() {
    return { failed: true };
  }

  render() {
    const { label, load } = this.props.section;
    const { failed, Content } = this.state;
    return (
      <Card
        title={<h2 className="shell__settings-title">{label}</h2>}
        variant="outlined"
        role="region"
        aria-label={label}
      >
        {failed ? (
          <>
            <p role="alert">无法打开此设置分区。请检查插件状态后重试。</p>
            <Button
              onClick={() =>
                this.setState({ failed: false, Content: lazy(load) })
              }
            >
              重试分区
            </Button>
          </>
        ) : (
          <Suspense fallback={<p role="status">正在加载此设置分区…</p>}>
            <Content />
          </Suspense>
        )}
      </Card>
    );
  }
}
