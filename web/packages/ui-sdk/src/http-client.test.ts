import { ListPluginsResponseSchema } from "@qisheng/proto/kernel/v1/plugin_pb";
import { afterEach, describe, expect, test, vi } from "vitest";
import {
  ApiError,
  readControlToken,
  request,
  writeControlToken,
} from "./index";

afterEach(() => vi.unstubAllGlobals());

function stubLocalStorage() {
  const values = new Map<string, string>();
  vi.stubGlobal("localStorage", {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => values.set(key, value),
    removeItem: (key: string) => values.delete(key),
  });
}

describe("接口请求", () => {
  test("只在声明需要令牌的请求上附加同源控制令牌", async () => {
    stubLocalStorage();
    writeControlToken("control");
    const fetch = vi
      .fn()
      .mockImplementation(() =>
        Response.json({ code: 200, message: "OK", data: null }),
      );
    vi.stubGlobal("fetch", fetch);
    await request("/api/system/plugins/demo/enable", null, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      requireControlToken: true,
    });
    const init = fetch.mock.calls[0]?.[1] as RequestInit;
    expect(init.mode).toBe("same-origin");
    expect(new Headers(init.headers).get("X-Qisheng-Control-Token")).toBe(
      "control",
    );
    expect(new Headers(init.headers).get("Content-Type")).toBe(
      "application/json",
    );
    await request("/api/system/plugins", null);
    expect(fetch).toHaveBeenLastCalledWith("/api/system/plugins", undefined);
  });

  test("控制令牌缺失时保留服务端错误码并提示重新打开", async () => {
    stubLocalStorage();
    const fetch = vi.fn().mockResolvedValue(
      Response.json(
        {
          code: 403,
          message: "需要控制令牌",
          errorCode: "CONTROL_TOKEN_REQUIRED",
          data: null,
        },
        { status: 403 },
      ),
    );
    vi.stubGlobal("fetch", fetch);
    await expect(
      request("/api/system/plugins/demo/retry", null, {
        method: "POST",
        requireControlToken: true,
      }),
    ).rejects.toMatchObject({
      errorCode: "CONTROL_TOKEN_REQUIRED",
      status: 403,
      message: expect.stringContaining("qisheng open"),
    });
    const init = fetch.mock.calls[0]?.[1] as RequestInit;
    expect(new Headers(init.headers).has("X-Qisheng-Control-Token")).toBe(
      false,
    );
  });

  test("登录会话失效后清除控制令牌", async () => {
    stubLocalStorage();
    writeControlToken("control");
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation(() =>
        Response.json(
          {
            code: 401,
            message: "请先登录奇胜",
            errorCode: "UNAUTHORIZED",
            data: null,
          },
          { status: 401 },
        ),
      ),
    );
    await expect(
      request("/login", null, { method: "POST" }),
    ).rejects.toMatchObject({
      status: 401,
    });
    expect(readControlToken()).toBe("control");
    await expect(
      request("/api/shell/theme-preference", null),
    ).rejects.toMatchObject({
      status: 401,
    });
    expect(readControlToken()).toBeNull();
  });

  test("读取统一响应并用生成的消息描述符补全默认值", async () => {
    const fetch = vi
      .fn()
      .mockResolvedValue(Response.json({ code: 200, message: "OK", data: {} }));
    vi.stubGlobal("fetch", fetch);
    const signal = new AbortController().signal;
    const result = await request(
      "/api/system/plugins",
      ListPluginsResponseSchema,
      { signal },
    );

    expect(fetch).toHaveBeenCalledWith("/api/system/plugins", { signal });
    expect(result.plugins).toEqual([]);
    expect(result.$typeName).toBe("kernel.v1.ListPluginsResponse");
  });

  test("保留服务返回的业务错误码和追踪 ID", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        Response.json(
          {
            code: 422,
            message: "配置校验失败",
            data: null,
            errorCode: "VALIDATION_FAILED",
            traceId: "trace-1",
          },
          { status: 422 },
        ),
      ),
    );

    const failure = request("/api/system/plugins", ListPluginsResponseSchema);
    await expect(failure).rejects.toBeInstanceOf(ApiError);
    await expect(failure).rejects.toMatchObject({
      message: "配置校验失败",
      errorCode: "VALIDATION_FAILED",
      traceId: "trace-1",
      status: 422,
    });
  });

  test("无数据接口接收 data 为 null 的成功响应", async () => {
    vi.stubGlobal(
      "fetch",
      vi
        .fn()
        .mockResolvedValue(
          Response.json({ code: 200, message: "OK", data: null }),
        ),
    );
    await expect(
      request("/api/shell/theme-preference", null, { method: "PUT" }),
    ).resolves.toBeUndefined();
  });

  test("无数据接口拒绝非 null 数据，有消息的接口仍按描述符解码", async () => {
    const fetch = vi
      .fn()
      .mockResolvedValueOnce(
        Response.json({ code: 200, message: "OK", data: {} }),
      )
      .mockResolvedValueOnce(
        Response.json({ code: 200, message: "OK", data: null }),
      );
    vi.stubGlobal("fetch", fetch);
    await expect(
      request("/api/shell/theme-preference", null),
    ).rejects.toMatchObject({
      errorCode: "INVALID_RESPONSE",
    });
    await expect(
      request("/api/system/plugins", ListPluginsResponseSchema),
    ).rejects.toMatchObject({
      errorCode: "INVALID_RESPONSE",
    });
  });

  test.each([
    () => new Response("网页"),
    () => Response.json({ code: 201, message: "OK", data: {} }),
    () => Response.json({ code: 200, message: "OK" }),
    () => Response.json({ code: 200, message: "OK", data: { plugins: 123 } }),
  ])("统一报告无效响应 %#", async (makeResponse) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(makeResponse()));
    await expect(
      request("/api/system/plugins", ListPluginsResponseSchema),
    ).rejects.toMatchObject({
      errorCode: "INVALID_RESPONSE",
      status: 200,
    });
  });

  test("区分断网和主动取消", async () => {
    const cause = new TypeError("Failed to fetch");
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(cause));
    await expect(
      request("/api/system/plugins", ListPluginsResponseSchema),
    ).rejects.toMatchObject({
      errorCode: "NETWORK_ERROR",
      cause,
    });

    const signal = AbortSignal.abort();
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(signal.reason));
    await expect(
      request("/api/system/plugins", ListPluginsResponseSchema, { signal }),
    ).rejects.toBe(signal.reason);
  });
});
