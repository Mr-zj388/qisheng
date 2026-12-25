import {
  ListServersResponseSchema,
  ServerSchema,
  type CreateServerRequestJson,
  type UpdateServerRequestJson,
} from "@qisheng/proto/mcp/v1/mcp_pb";
import { request } from "@qisheng/ui-sdk";

const path = "/api/mcp/servers";
const serverPath = (id: string) => path + "/" + encodeURIComponent(id);

export function listServers(signal: AbortSignal) {
  return request(path, ListServersResponseSchema, { signal });
}

function json(
  method: "POST" | "PUT",
  settings: CreateServerRequestJson | UpdateServerRequestJson,
) {
  return {
    method,
    requireControlToken: true,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(settings),
  };
}

export function createServer(settings: CreateServerRequestJson) {
  return request(path, ServerSchema, json("POST", settings));
}

export function updateServer(id: string, settings: UpdateServerRequestJson) {
  return request(serverPath(id), null, json("PUT", settings));
}

export function deleteServer(id: string) {
  return request(serverPath(id), null, {
    method: "DELETE",
    requireControlToken: true,
  });
}

export function reconnectServer(id: string) {
  return request(serverPath(id) + "/reconnect", null, {
    method: "POST",
    requireControlToken: true,
  });
}
