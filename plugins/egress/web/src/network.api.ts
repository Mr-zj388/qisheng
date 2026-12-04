import {
  GetSettingsResponseSchema,
  TestConnectionResponseSchema,
  type TestConnectionRequestJson,
  type UpdateSettingsRequestJson,
} from "@qisheng/proto/egress/v1/egress_pb";
import { request } from "@qisheng/ui-sdk";

const path = "/api/egress/settings";

export function getSettings(signal: AbortSignal) {
  return request(path, GetSettingsResponseSchema, { signal });
}

export function updateSettings(settings: UpdateSettingsRequestJson) {
  return request(path, null, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(settings),
  });
}

export function testConnection(target: TestConnectionRequestJson) {
  return request(path + "/test", TestConnectionResponseSchema, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(target),
  });
}
