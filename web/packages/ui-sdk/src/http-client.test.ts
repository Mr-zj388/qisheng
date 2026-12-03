import { ListPluginsResponseSchema } from "@qisheng/proto/kernel/v1/plugin_pb";
import { afterEach, describe, expect, test, vi } from "vitest";
import { ApiError, request } from "./index";

afterEach(() => vi.unstubAllGlobals());

describe("接口请求", () => {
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
