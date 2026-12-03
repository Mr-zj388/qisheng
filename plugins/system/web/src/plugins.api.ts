import { ListPluginsResponseSchema } from "@qisheng/proto/system/v1/plugins_pb";
import { request } from "@qisheng/ui-sdk";

export function listPlugins(signal: AbortSignal) {
  return request("/api/system/plugins", ListPluginsResponseSchema, { signal });
}
