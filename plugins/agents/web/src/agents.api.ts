import {
  GetDefaultAgentResponseSchema,
  type UpdateDefaultAgentRequestJson,
} from "@qisheng/proto/agents/v1/agents_pb";
import { request } from "@qisheng/ui-sdk";

const path = "/api/agents/default";

export function getDefaultAgent(signal: AbortSignal) {
  return request(path, GetDefaultAgentResponseSchema, { signal });
}

export function updateDefaultAgent(settings: UpdateDefaultAgentRequestJson) {
  return request(path, null, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(settings),
  });
}
