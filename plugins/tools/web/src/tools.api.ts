import {
  GetDefaultApprovalModeResponseSchema,
  ListApprovalRulesResponseSchema,
  ListToolsResponseSchema,
  type UpdateDefaultApprovalModeRequestJson,
} from "@qisheng/proto/tools/v1/tools_pb";
import { request } from "@qisheng/ui-sdk";

const path = "/api/tools";

export function listTools(signal: AbortSignal) {
  return request(path, ListToolsResponseSchema, { signal });
}

export function getDefaultApprovalMode(signal: AbortSignal) {
  return request(path + "/settings", GetDefaultApprovalModeResponseSchema, {
    signal,
  });
}

export function updateDefaultApprovalMode(
  settings: UpdateDefaultApprovalModeRequestJson,
) {
  return request(path + "/settings", null, {
    method: "PUT",
    requireControlToken: true,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(settings),
  });
}

export function listApprovalRules(signal: AbortSignal) {
  return request(path + "/approval-rules", ListApprovalRulesResponseSchema, {
    signal,
  });
}

export function deleteApprovalRule(id: string) {
  return request(path + "/approval-rules/" + encodeURIComponent(id), null, {
    method: "DELETE",
    requireControlToken: true,
  });
}
