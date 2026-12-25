import { afterEach, expect, it, vi } from "vitest";
import { ConnectionState } from "@qisheng/proto/mcp/v1/mcp_pb";
import {
  listServers,
  createServer,
  updateServer,
  reconnectServer,
  deleteServer,
} from "./mcp.api";

afterEach(() => vi.unstubAllGlobals());

it("还原停用状态、空工具列表与非敏感配置", async () => {
  vi.stubGlobal("fetch", async () =>
    Response.json({
      code: 200,
      message: "OK",
      data: {
        items: [
          {
            id: "server",
            state: "CONNECTION_STATE_DISABLED",
            config: { command: "cmd", name: "本机", enabled: false },
            hasCredentials: true,
          },
        ],
      },
    }),
  );
  const result = await listServers(new AbortController().signal);
  expect(result.items[0]).toMatchObject({
    id: "server",
    state: ConnectionState.DISABLED,
    hasCredentials: true,
    tools: [],
    config: { args: [], env: {}, enabled: false },
  });
});

it("所有写入携带控制令牌，省略凭据和主动清除传不同请求", async () => {
  const fetch = vi
    .fn()
    .mockImplementation(() =>
      Response.json({ code: 200, message: "OK", data: null }),
    );
  fetch.mockResolvedValueOnce(
    Response.json(
      { code: 201, message: "Created", data: { id: "one" } },
      { status: 201 },
    ),
  );
  vi.stubGlobal("localStorage", { getItem: () => "control" });
  vi.stubGlobal("fetch", fetch);
  const config = { name: "demo", url: "https://example.org" };
  await createServer({ config, credentials: { token: "secret" } });
  await updateServer("a/b", { config });
  await updateServer("a/b", { config, credentials: {} });
  await reconnectServer("a/b");
  await deleteServer("a/b");
  expect(
    fetch.mock.calls.map(([path, init]) => [
      path,
      init.method,
      init.headers.get("X-Qisheng-Control-Token"),
    ]),
  ).toEqual([
    ["/api/mcp/servers", "POST", "control"],
    ["/api/mcp/servers/a%2Fb", "PUT", "control"],
    ["/api/mcp/servers/a%2Fb", "PUT", "control"],
    ["/api/mcp/servers/a%2Fb/reconnect", "POST", "control"],
    ["/api/mcp/servers/a%2Fb", "DELETE", "control"],
  ]);
  expect(JSON.parse(fetch.mock.calls[1]![1].body)).toEqual({ config });
  expect(JSON.parse(fetch.mock.calls[2]![1].body)).toEqual({
    config,
    credentials: {},
  });
});
