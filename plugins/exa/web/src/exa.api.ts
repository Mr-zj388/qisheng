import {
  GetSettingsResponseSchema,
  type UpdateSettingsRequestJson,
} from "@qisheng/proto/exa/v1/settings_pb";
import { request } from "@qisheng/ui-sdk";

const path = "/api/exa/settings";

export function getSettings(signal: AbortSignal) {
  return request(path, GetSettingsResponseSchema, { signal });
}

export function updateSettings(settings: UpdateSettingsRequestJson) {
  return request(path, GetSettingsResponseSchema, {
    method: "PUT",
    requireControlToken: true,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(settings),
  });
}
