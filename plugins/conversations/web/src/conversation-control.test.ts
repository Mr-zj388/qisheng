import { create } from "@bufbuild/protobuf";
import { ConversationItemSchema } from "@qisheng/proto/common/v1/conversation_item_pb";
import { RunStatus } from "@qisheng/proto/common/v1/run_event_pb";
import {
  ConversationEventSchema,
  GetConversationResponseSchema,
  PendingApprovalSchema,
  RecoveryAction,
  ToolActivitySchema,
} from "@qisheng/proto/conversations/v1/conversations_pb";
import { afterEach, describe, expect, it, vi } from "vitest";
import { decideApprovals, extendRun, resumeRun } from "./conversations.api";
import { applyEvent, fromSnapshot, getRunControl } from "./useConversation";

afterEach(() => vi.unstubAllGlobals());

describe("会话控制接口", () => {
  it("审批、追加步数和恢复接口携带控制令牌并请求对应控制路径", async () => {
    const fetch = vi.fn().mockImplementation(() =>
      Response.json(
        {
          code: 202,
          message: "Accepted",
          data: {
            runId: "run/1",
            eventsUrl: "/api/conversations/c%2F1/events",
          },
        },
        { status: 202 },
      ),
    );
    vi.stubGlobal("localStorage", { getItem: () => "secret-token" });
    vi.stubGlobal("fetch", fetch);

    await decideApprovals("c/1", "run/1", {
      viewRevision: "rev-1",
      decisions: [{ approvalId: "ap-1", approved: true }],
    });
    await extendRun("c/1", "run/1", { viewRevision: "rev-1" });
    await resumeRun("c/1", "run/1", {
      viewRevision: "rev-1",
      choices: [{ callId: "call-1", action: "RECOVERY_ACTION_SKIP" }],
    });

    expect(fetch).toHaveBeenCalledTimes(3);
    expect(fetch.mock.calls[0]?.[0]).toBe(
      "/api/conversations/control/c%2F1/runs/run%2F1/approvals",
    );
    expect(fetch.mock.calls[1]?.[0]).toBe(
      "/api/conversations/control/c%2F1/runs/run%2F1/extend",
    );
    expect(fetch.mock.calls[2]?.[0]).toBe(
      "/api/conversations/control/c%2F1/runs/run%2F1/resume",
    );
    for (const [, options] of fetch.mock.calls) {
      expect(options.method).toBe("POST");
      expect(options.headers.get("X-Qisheng-Control-Token")).toBe(
        "secret-token",
      );
    }
    expect(JSON.parse(fetch.mock.calls[0]?.[1].body)).toEqual({
      viewRevision: "rev-1",
      decisions: [{ approvalId: "ap-1", approved: true }],
    });
    expect(JSON.parse(fetch.mock.calls[2]?.[1].body)).toEqual({
      viewRevision: "rev-1",
      choices: [{ callId: "call-1", action: "RECOVERY_ACTION_SKIP" }],
    });
  });
});

describe("工具运行挂起与恢复视图状态", () => {
  it("从详情快照识别等待审批、步数暂停与结果未知恢复三种状态", () => {
    const waitingApproval = fromSnapshot(
      create(GetConversationResponseSchema, {
        activeRunId: "run-1",
        runStatus: RunStatus.WAITING_APPROVAL,
        viewRevision: "rev-1",
        pendingApprovals: [
          create(PendingApprovalSchema, {
            approvalId: "ap-1",
            evaluation: { callId: "call-1" },
          }),
          create(PendingApprovalSchema, {
            approvalId: "ap-2",
            evaluation: { callId: "call-2" },
          }),
        ],
      }),
    );
    expect(getRunControl(waitingApproval)).toEqual({
      kind: "waiting_approval",
      runId: "run-1",
      approvalIds: ["ap-1", "ap-2"],
      approvals: [
        {
          approvalId: "ap-1",
          toolName: "call-1",
          riskLabel: "未分级",
          riskTone: "default",
        },
        {
          approvalId: "ap-2",
          toolName: "call-2",
          riskLabel: "未分级",
          riskTone: "default",
        },
      ],
    });

    const waitingContinuation = fromSnapshot(
      create(GetConversationResponseSchema, {
        activeRunId: "run-2",
        runStatus: RunStatus.WAITING_CONTINUATION,
        viewRevision: "rev-2",
      }),
    );
    expect(getRunControl(waitingContinuation)).toEqual({
      kind: "waiting_continuation",
      runId: "run-2",
    });

    const unknownRecovery = fromSnapshot(
      create(GetConversationResponseSchema, {
        lastRunId: "run-3",
        runStatus: RunStatus.INTERRUPTED,
        lastRun: { status: RunStatus.INTERRUPTED },
        unknownCalls: ["call-3"],
        viewRevision: "rev-3",
      }),
    );
    expect(getRunControl(unknownRecovery)).toEqual({
      kind: "needs_recovery",
      runId: "run-3",
      unknownCalls: ["call-3"],
    });

    const unsettledReadRecovery = fromSnapshot(
      create(GetConversationResponseSchema, {
        lastRunId: "run-4",
        runStatus: RunStatus.STOPPED,
        lastRun: { status: RunStatus.STOPPED },
        items: [
          create(ConversationItemSchema, {
            id: "item-1",
            content: {
              case: "toolCall",
              value: { callId: "call-4", name: "web_read" },
            },
          }),
        ],
        toolActivities: {
          "call-4": create(ToolActivitySchema, { runId: "run-4" }),
        },
        viewRevision: "rev-4",
      }),
    );
    expect(getRunControl(unsettledReadRecovery)).toEqual({
      kind: "needs_recovery",
      runId: "run-4",
      unknownCalls: [],
    });

    const normalStopped = fromSnapshot(
      create(GetConversationResponseSchema, {
        lastRunId: "run-5",
        runStatus: RunStatus.STOPPED,
        lastRun: { status: RunStatus.STOPPED },
        items: [
          create(ConversationItemSchema, {
            id: "item-1",
            content: {
              case: "toolCall",
              value: { callId: "call-5", name: "web_read" },
            },
          }),
          create(ConversationItemSchema, {
            id: "item-2",
            content: {
              case: "toolResult",
              value: { callId: "call-5" },
            },
          }),
        ],
        viewRevision: "rev-5",
      }),
    );
    expect(getRunControl(normalStopped)).toBeUndefined();
  });

  it("实时 SSE 事件驱动挂起、恢复和结果未知状态流转不锁死", () => {
    let view = fromSnapshot(
      create(GetConversationResponseSchema, {
        lastSequence: 1n,
        viewRevision: "rev-1",
      }),
    );

    view = applyEvent(
      view,
      create(ConversationEventSchema, {
        sequence: 2n,
        runId: "run-1",
        type: "run_started",
        content: {
          case: "run",
          value: {
            runId: "run-1",
            event: { case: "runStarted", value: {} },
          },
        },
      }),
    );
    view = applyEvent(
      view,
      create(ConversationEventSchema, {
        sequence: 3n,
        runId: "run-1",
        type: "item_completed",
        content: {
          case: "run",
          value: {
            runId: "run-1",
            event: {
              case: "itemCompleted",
              value: {
                id: "tc-1",
                content: {
                  case: "toolCall",
                  value: { callId: "call-1", name: "web_delete" },
                },
              },
            },
          },
        },
      }),
    );
    view = applyEvent(
      view,
      create(ConversationEventSchema, {
        sequence: 4n,
        runId: "run-1",
        type: "approval_requested",
        evaluation: { callId: "call-1" },
        content: {
          case: "run",
          value: {
            runId: "run-1",
            event: {
              case: "approvalRequested",
              value: { approvalId: "ap-1", callId: "call-1" },
            },
          },
        },
      }),
    );
    view = applyEvent(
      view,
      create(ConversationEventSchema, {
        sequence: 5n,
        runId: "run-1",
        type: "run_paused",
        content: {
          case: "runPaused",
          value: { status: RunStatus.WAITING_APPROVAL },
        },
      }),
    );
    expect(getRunControl(view)).toEqual({
      kind: "waiting_approval",
      runId: "run-1",
      approvalIds: ["ap-1"],
      approvals: [
        {
          approvalId: "ap-1",
          toolName: "web_delete",
          riskLabel: "未分级",
          riskTone: "default",
        },
      ],
    });

    view = applyEvent(
      view,
      create(ConversationEventSchema, {
        sequence: 6n,
        runId: "run-1",
        type: "approval_decided",
        content: {
          case: "approvalDecided",
          value: { approvalId: "ap-1", callId: "call-1", approved: true },
        },
      }),
    );
    view = applyEvent(
      view,
      create(ConversationEventSchema, {
        sequence: 7n,
        runId: "run-1",
        type: "run_resumed",
        content: { case: "runResumed", value: {} },
      }),
    );
    expect(getRunControl(view)).toBeUndefined();

    view = applyEvent(
      view,
      create(ConversationEventSchema, {
        sequence: 8n,
        runId: "run-1",
        type: "tool_result_unknown",
        content: {
          case: "toolResultUnknown",
          value: { callId: "call-1" },
        },
      }),
    );
    view = applyEvent(
      view,
      create(ConversationEventSchema, {
        sequence: 9n,
        runId: "run-1",
        type: "run_finished",
        content: {
          case: "run",
          value: {
            runId: "run-1",
            event: {
              case: "runFinished",
              value: { status: RunStatus.INTERRUPTED },
            },
          },
        },
      }),
    );
    expect(getRunControl(view)).toEqual({
      kind: "needs_recovery",
      runId: "run-1",
      unknownCalls: ["call-1"],
    });

    view = applyEvent(
      view,
      create(ConversationEventSchema, {
        sequence: 10n,
        runId: "run-1",
        type: "tool_recovery_decided",
        content: {
          case: "toolRecoveryDecided",
          value: { callId: "call-1", action: RecoveryAction.SKIP },
        },
      }),
    );
    view = applyEvent(
      view,
      create(ConversationEventSchema, {
        sequence: 11n,
        runId: "run-1",
        type: "run_resumed",
        content: { case: "runResumed", value: {} },
      }),
    );
    view = applyEvent(
      view,
      create(ConversationEventSchema, {
        sequence: 12n,
        runId: "run-1",
        type: "run_paused",
        content: {
          case: "runPaused",
          value: { status: RunStatus.WAITING_CONTINUATION },
        },
      }),
    );
    expect(getRunControl(view)).toEqual({
      kind: "waiting_continuation",
      runId: "run-1",
    });
  });

  it("待处理工具调用严格按当前运行 ID 过滤，不混入历史中断运行的遗留调用", () => {
    const viewWithActiveRun = fromSnapshot(
      create(GetConversationResponseSchema, {
        activeRunId: "run-b",
        runStatus: RunStatus.RUNNING,
        viewRevision: "rev-b",
        items: [
          create(ConversationItemSchema, {
            id: "item-a",
            content: {
              case: "toolCall",
              value: { callId: "call-old", name: "web_fetch" },
            },
          }),
          create(ConversationItemSchema, {
            id: "item-b",
            content: {
              case: "toolCall",
              value: { callId: "call-current", name: "web_search" },
            },
          }),
        ],
        toolActivities: {
          "call-old": create(ToolActivitySchema, { runId: "run-a" }),
          "call-current": create(ToolActivitySchema, { runId: "run-b" }),
        },
      }),
    );
    expect(viewWithActiveRun.pendingToolCalls).toEqual(["call-current"]);

    const stoppedNewRun = fromSnapshot(
      create(GetConversationResponseSchema, {
        lastRunId: "run-b",
        runStatus: RunStatus.STOPPED,
        lastRun: { status: RunStatus.STOPPED },
        viewRevision: "rev-b2",
        items: [
          create(ConversationItemSchema, {
            id: "item-a",
            content: {
              case: "toolCall",
              value: { callId: "call-old", name: "web_fetch" },
            },
          }),
          create(ConversationItemSchema, {
            id: "item-b",
            content: {
              case: "toolCall",
              value: { callId: "call-b-done", name: "web_search" },
            },
          }),
          create(ConversationItemSchema, {
            id: "item-b-result",
            content: {
              case: "toolResult",
              value: { callId: "call-b-done" },
            },
          }),
        ],
        toolActivities: {
          "call-old": create(ToolActivitySchema, { runId: "run-a" }),
          "call-b-done": create(ToolActivitySchema, { runId: "run-b" }),
        },
      }),
    );
    expect(stoppedNewRun.pendingToolCalls).toEqual([]);
    expect(getRunControl(stoppedNewRun)).toBeUndefined();

    const staleEventIgnored = applyEvent(
      viewWithActiveRun,
      create(ConversationEventSchema, {
        sequence: 10n,
        runId: "run-a",
        type: "item_completed",
        content: {
          case: "run",
          value: {
            runId: "run-a",
            event: {
              case: "itemCompleted",
              value: {
                id: "item-a-2",
                content: {
                  case: "toolCall",
                  value: { callId: "call-old-2", name: "web_fetch" },
                },
              },
            },
          },
        },
      }),
    );
    expect(staleEventIgnored.pendingToolCalls).toEqual(["call-current"]);
  });

  it("等待审批控制态逐项提供工具名、风险分级中文标签与目标源站（省略时不展示，绝不暴露指纹）", () => {
    const view = fromSnapshot(
      create(GetConversationResponseSchema, {
        activeRunId: "run-approval",
        runStatus: RunStatus.WAITING_APPROVAL,
        viewRevision: "rev-ap",
        items: [
          create(ConversationItemSchema, {
            id: "tc-1",
            content: {
              case: "toolCall",
              value: { callId: "call-1", name: "web_fetch" },
            },
          }),
        ],
        toolActivities: {
          "call-1": create(ToolActivitySchema, { runId: "run-approval" }),
        },
        pendingApprovals: [
          create(PendingApprovalSchema, {
            approvalId: "ap-1",
            evaluation: {
              callId: "call-1",
              riskLevel: 1,
              destinationOrigin: "https://example.com",
              approvalFingerprint: "secret-fingerprint-1",
              toolSource: { originalName: "fetch_raw" },
            },
          }),
          create(PendingApprovalSchema, {
            approvalId: "ap-2",
            evaluation: {
              callId: "call-2",
              riskLevel: 2,
              toolSource: { originalName: "notes_create" },
            },
          }),
          create(PendingApprovalSchema, {
            approvalId: "ap-3",
            evaluation: {
              callId: "call-3",
              riskLevel: 3,
              destinationOrigin: "https://api.danger.test:8443",
              approvalFingerprint: "secret-fingerprint-3",
            },
          }),
          create(PendingApprovalSchema, {
            approvalId: "ap-4",
            evaluation: {
              callId: "call-4",
              riskLevel: 0,
            },
          }),
        ],
      }),
    );

    const control = getRunControl(view);
    expect(control).toEqual({
      kind: "waiting_approval",
      runId: "run-approval",
      approvalIds: ["ap-1", "ap-2", "ap-3", "ap-4"],
      approvals: [
        {
          approvalId: "ap-1",
          toolName: "web_fetch",
          riskLabel: "只读",
          riskTone: "default",
          destinationOrigin: "https://example.com",
        },
        {
          approvalId: "ap-2",
          toolName: "notes_create",
          riskLabel: "会改动数据",
          riskTone: "warning",
        },
        {
          approvalId: "ap-3",
          toolName: "call-3",
          riskLabel: "危险",
          riskTone: "error",
          destinationOrigin: "https://api.danger.test:8443",
        },
        {
          approvalId: "ap-4",
          toolName: "call-4",
          riskLabel: "未分级",
          riskTone: "default",
        },
      ],
    });
    expect(JSON.stringify(control)).not.toContain("secret-fingerprint");
  });

  it("待审批项展示普通参数、按 200 字符截断长参数、省略空参数并对目标源站做 ASCII punycode 规范化", () => {
    const longContent = "写".repeat(210);
    const longRawArgs = JSON.stringify({
      path: "/notes/todo.md",
      content: longContent,
    });
    const expectedTruncated = `${Array.from(longRawArgs).slice(0, 200).join("")}…`;

    const snapshotView = fromSnapshot(
      create(GetConversationResponseSchema, {
        activeRunId: "run-args",
        runStatus: RunStatus.WAITING_APPROVAL,
        viewRevision: "rev-args",
        items: [
          create(ConversationItemSchema, {
            id: "tc-short",
            content: {
              case: "toolCall",
              value: {
                callId: "call-short",
                name: "fs_write",
                rawArguments: '{"path":"/tmp/a.txt","content":"hello"}',
              },
            },
          }),
          create(ConversationItemSchema, {
            id: "tc-long",
            content: {
              case: "toolCall",
              value: {
                callId: "call-long",
                name: "fs_write",
                rawArguments: longRawArgs,
              },
            },
          }),
          create(ConversationItemSchema, {
            id: "tc-empty",
            content: {
              case: "toolCall",
              value: {
                callId: "call-empty",
                name: "shell_exec",
                rawArguments: "   ",
              },
            },
          }),
        ],
        toolActivities: {
          "call-short": create(ToolActivitySchema, { runId: "run-args" }),
          "call-long": create(ToolActivitySchema, { runId: "run-args" }),
          "call-empty": create(ToolActivitySchema, { runId: "run-args" }),
        },
        pendingApprovals: [
          create(PendingApprovalSchema, {
            approvalId: "ap-short",
            evaluation: {
              callId: "call-short",
              riskLevel: 2,
              destinationOrigin: "https://еxample.com",
            },
          }),
          create(PendingApprovalSchema, {
            approvalId: "ap-long",
            evaluation: {
              callId: "call-long",
              riskLevel: 3,
            },
          }),
          create(PendingApprovalSchema, {
            approvalId: "ap-empty",
            evaluation: {
              callId: "call-empty",
              riskLevel: 3,
            },
          }),
        ],
      }),
    );

    expect(getRunControl(snapshotView)).toEqual({
      kind: "waiting_approval",
      runId: "run-args",
      approvalIds: ["ap-short", "ap-long", "ap-empty"],
      approvals: [
        {
          approvalId: "ap-short",
          toolName: "fs_write",
          riskLabel: "会改动数据",
          riskTone: "warning",
          destinationOrigin: "https://xn--xample-2of.com",
          argumentsPreview: '{"path":"/tmp/a.txt","content":"hello"}',
        },
        {
          approvalId: "ap-long",
          toolName: "fs_write",
          riskLabel: "危险",
          riskTone: "error",
          argumentsPreview: expectedTruncated,
        },
        {
          approvalId: "ap-empty",
          toolName: "shell_exec",
          riskLabel: "危险",
          riskTone: "error",
        },
      ],
    });

    let liveView = fromSnapshot(
      create(GetConversationResponseSchema, {
        lastSequence: 1n,
        viewRevision: "rev-live",
      }),
    );
    liveView = applyEvent(
      liveView,
      create(ConversationEventSchema, {
        sequence: 2n,
        runId: "run-live",
        type: "run_started",
        content: {
          case: "run",
          value: {
            runId: "run-live",
            event: { case: "runStarted", value: {} },
          },
        },
      }),
    );
    liveView = applyEvent(
      liveView,
      create(ConversationEventSchema, {
        sequence: 3n,
        runId: "run-live",
        type: "item_completed",
        content: {
          case: "run",
          value: {
            runId: "run-live",
            event: {
              case: "itemCompleted",
              value: {
                id: "tc-live",
                content: {
                  case: "toolCall",
                  value: {
                    callId: "call-live",
                    name: "fs_delete",
                    rawArguments: '{"path":"/data/secret.db"}',
                  },
                },
              },
            },
          },
        },
      }),
    );
    liveView = applyEvent(
      liveView,
      create(ConversationEventSchema, {
        sequence: 4n,
        runId: "run-live",
        type: "approval_requested",
        evaluation: { callId: "call-live", riskLevel: 3 },
        content: {
          case: "run",
          value: {
            runId: "run-live",
            event: {
              case: "approvalRequested",
              value: { approvalId: "ap-live", callId: "call-live" },
            },
          },
        },
      }),
    );
    liveView = applyEvent(
      liveView,
      create(ConversationEventSchema, {
        sequence: 5n,
        runId: "run-live",
        type: "run_paused",
        content: {
          case: "runPaused",
          value: { status: RunStatus.WAITING_APPROVAL },
        },
      }),
    );

    expect(getRunControl(liveView)).toEqual({
      kind: "waiting_approval",
      runId: "run-live",
      approvalIds: ["ap-live"],
      approvals: [
        {
          approvalId: "ap-live",
          toolName: "fs_delete",
          riskLabel: "危险",
          riskTone: "error",
          argumentsPreview: '{"path":"/data/secret.db"}',
        },
      ],
    });
  });
});
