import { afterEach, expect, it, vi } from "vitest";
import { ToolRiskLevel } from "@qisheng/proto/tools/v1/tools_pb";
import {
  listTools,
  listApprovalRules,
  deleteApprovalRule,
  updateDefaultApprovalMode,
} from "./tools.api";

afterEach(() => vi.unstubAllGlobals());

it("目录保留分级，空规则列表按协议还原为空数组", async () => {
  const fetch = vi
    .fn()
    .mockResolvedValueOnce(
      Response.json({
        code: 200,
        message: "OK",
        data: {
          tools: [
            { name: "current_time", riskLevel: "TOOL_RISK_LEVEL_READ_ONLY" },
          ],
        },
      }),
    )
    .mockResolvedValueOnce(
      Response.json({ code: 200, message: "OK", data: {} }),
    );
  vi.stubGlobal("fetch", fetch);
  const signal = new AbortController().signal;
  expect((await listTools(signal)).tools[0]).toMatchObject({
    name: "current_time",
    riskLevel: ToolRiskLevel.READ_ONLY,
    concurrencySafe: false,
  });
  expect((await listApprovalRules(signal)).rules).toEqual([]);
});

it("修改默认模式和撤销规则须携带本登录会话的控制令牌", async () => {
  const fetch = vi
    .fn()
    .mockImplementation(() =>
      Response.json({ code: 200, message: "OK", data: null }),
    );
  vi.stubGlobal("localStorage", { getItem: () => "control" });
  vi.stubGlobal("fetch", fetch);
  await updateDefaultApprovalMode({ mode: "APPROVAL_MODE_FULL_ACCESS" });
  await deleteApprovalRule("rule/1");
  expect(fetch.mock.calls[0]?.[0]).toBe("/api/tools/settings");
  expect(fetch.mock.calls[0]?.[1].method).toBe("PUT");
  expect(fetch.mock.calls[1]?.[0]).toBe("/api/tools/approval-rules/rule%2F1");
  expect(fetch.mock.calls[1]?.[1].method).toBe("DELETE");
  for (const [, options] of fetch.mock.calls)
    expect(options.headers.get("X-Qisheng-Control-Token")).toBe("control");
});
