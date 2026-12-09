import {
  ListPluginsResponseSchema,
  PreviewDisablePluginResponseSchema,
} from "@qisheng/proto/system/v1/plugins_pb";
import { request } from "@qisheng/ui-sdk";

const path = "/api/system/plugins";

export function listPlugins(signal: AbortSignal) {
  return request(path, ListPluginsResponseSchema, { signal });
}

export function watchPluginChanges(after: bigint, onChange: () => void) {
  const source = new EventSource(`${path}/events?after=${after}`);
  // 事件只通知状态变更，完整快照同时提供 PID、重启计数和历史。
  source.addEventListener("plugin_state_changed", onChange);
  return source;
}

export function previewDisablePlugin(id: string) {
  return request(
    `${path}/${encodeURIComponent(id)}/preview-disable`,
    PreviewDisablePluginResponseSchema,
    { method: "POST", requireControlToken: true },
  );
}

export type PluginControlAction = "enable" | "disable" | "retry";

export function controlPlugin(id: string, action: PluginControlAction) {
  return request(`${path}/${encodeURIComponent(id)}/${action}`, null, {
    method: "POST",
    requireControlToken: true,
  });
}
