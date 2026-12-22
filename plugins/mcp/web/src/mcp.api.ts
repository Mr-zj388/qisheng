import {
  ListServersResponseSchema,
  ServerSchema,
  type SaveServerRequestJson,
} from "@qisheng/proto/mcp/v1/mcp_pb";
import { request } from "@qisheng/ui-sdk";

const path = "/api/mcp/servers";
const serverPath = (id: string) => path + "/" + encodeURIComponent(id);

export function listServers(signal: AbortSignal) {
  return request(path, ListServersResponseSchema, { signal });
}

function save(method: string, settings: SaveServerRequestJson) {
  return {
    method,
    requireControlToken: true,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(settings),
  };
}

export function createServer(settings: SaveServerRequestJson) {
  return request(path, ServerSchema, save("POST", settings));
}

export function updateServer(id: string, settings: SaveServerRequestJson) {
  return request(serverPath(id), null, save("PUT", settings));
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
