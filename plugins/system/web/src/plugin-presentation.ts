import { ExecutionMode, PluginState } from "@qisheng/proto/kernel/v1/plugin_pb";
import type { PluginStatus } from "@qisheng/proto/system/v1/plugins_pb";
import { getPluginStatePresentation } from "@qisheng/ui-sdk";
import type { GlobalToken } from "antd";

export function getExecutionModeLabel({
  executionMode,
  pid,
}: Pick<PluginStatus, "executionMode" | "pid">) {
  if (executionMode === ExecutionMode.IN_PROCESS) return "进程内";
  if (executionMode === ExecutionMode.OUT_OF_PROCESS)
    return pid ? `进程外 · PID ${pid}` : "进程外";
  return "运行方式未知";
}

export function getPluginStateColor(state: PluginState, token: GlobalToken) {
  switch (getPluginStatePresentation(state).color) {
    case "warning":
      return token.colorWarning;
    case "processing":
      return token.colorInfo;
    case "success":
      return token.colorSuccess;
    case "error":
      return token.colorError;
    default:
      return token.colorTextTertiary;
  }
}

const secondsFormat = new Intl.NumberFormat("zh-CN", {
  maximumFractionDigits: 2,
});

export function formatDuration(ms: number) {
  if (ms < 1000) return `${Math.round(ms)} ms`;
  if (ms < 60_000) return `${secondsFormat.format(ms / 1000)} 秒`;
  const minutes = Math.floor(ms / 60_000);
  const seconds = Math.floor(ms / 1000) % 60;
  return `${minutes} 分 ${seconds} 秒`;
}
