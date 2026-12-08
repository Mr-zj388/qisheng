import { PluginState } from "@qisheng/proto/kernel/v1/plugin_pb";
import { Tag } from "antd";

const states: Record<PluginState, { label: string; color?: string }> = {
  [PluginState.UNSPECIFIED]: { label: "未知" },
  [PluginState.WAITING_DEPENDENCIES]: { label: "等待依赖", color: "warning" },
  [PluginState.LOADING]: { label: "加载中", color: "processing" },
  [PluginState.RUNNING]: { label: "运行中", color: "success" },
  [PluginState.UNLOADING]: { label: "卸载中", color: "processing" },
  [PluginState.UNLOADED]: { label: "已卸载" },
  [PluginState.FAILED]: { label: "失败", color: "error" },
  [PluginState.DISABLED]: { label: "已停用" },
};

/** 为标签、依赖关系图和启动时间线提供统一的状态文案与语义颜色。 */
export function getPluginStatePresentation(state: PluginState) {
  return states[state] ?? states[PluginState.UNSPECIFIED];
}

/** 统一显示内核插件的生命周期状态。 */
export function AppPluginState({ state }: { state: PluginState }) {
  const { label, color } = getPluginStatePresentation(state);
  return <Tag color={color}>{label}</Tag>;
}
