import {
  ConversationListEventType,
  QuestionType,
  type BranchNavigation,
  type ConversationEvent,
  type ConversationListEvent,
  type GetConversationResponse,
  type PendingApproval,
} from "@qisheng/proto/conversations/v1/conversations_pb";
import {
  IncompleteReason,
  ItemStatus,
  MessageRole,
  type ConversationItem,
  type ModelRef,
} from "@qisheng/proto/common/v1/conversation_item_pb";
import {
  RunStatus,
  type RetryScheduled,
} from "@qisheng/proto/common/v1/run_event_pb";
import { useMutation } from "@tanstack/react-query";
import { ApiError } from "@qisheng/ui-sdk";
import { useCallback, useEffect, useRef, useState } from "react";
import {
  isServiceUnavailable,
  maxStartupRetries,
  startupRetryIntervalMs,
} from "./conversation-startup";
import * as api from "./conversations.api";

export const conversationListKey = ["conversations", "list"];

export interface Message {
  id: string;
  user: boolean;
  text: string;
  continued?: boolean;
  pending?: boolean;
  thinking?: boolean;
  compaction?: boolean;
  streaming?: boolean;
  status?: ItemStatus;
  incompleteReason?: IncompleteReason;
  modelLabel?: string;
}

export type ApprovalRiskTone = "default" | "warning" | "error";

export interface PendingApprovalSummary {
  approvalId: string;
  toolName: string;
  riskLabel: string;
  riskTone: ApprovalRiskTone;
  destinationOrigin?: string;
  argumentsPreview?: string;
}

export interface ConversationView {
  sequence: bigint;
  messages: Message[];
  runId: string;
  runStatus: RunStatus;
  compacting: boolean;
  lastRunStatus: RunStatus;
  lastRunId: string;
  pendingApprovals: PendingApproval[];
  unknownCalls: string[];
  pendingToolCalls: string[];
  toolCallNames: Record<string, string>;
  toolCallArguments: Record<string, string>;
  error: string;
  compactionError: string;
  thinkingLevels: string[];
  modelName: string;
  model?: ModelRef;
  activeModelLabel: string;
  branches?: BranchNavigation;
  branchDamaged: boolean;
  revision: string;
  retry?: RetryScheduled;
}

export type RunControlState =
  | {
      kind: "waiting_approval";
      runId: string;
      approvalIds: string[];
      approvals: PendingApprovalSummary[];
    }
  | { kind: "waiting_continuation"; runId: string }
  | { kind: "needs_recovery"; runId: string; unknownCalls: string[] };

const maxApprovalArgumentsChars = 200;

function extractToolCallArguments(call: {
  rawArguments?: string;
  arguments?: Record<string, unknown>;
}): string {
  const raw = call.rawArguments?.trim();
  if (raw) return raw;
  if (call.arguments && Object.keys(call.arguments).length > 0) {
    return JSON.stringify(call.arguments);
  }
  return "";
}

function truncateApprovalArguments(raw?: string): string | undefined {
  const trimmed = raw?.trim();
  if (!trimmed) return undefined;
  const chars = Array.from(trimmed);
  if (chars.length <= maxApprovalArgumentsChars) return trimmed;
  return `${chars.slice(0, maxApprovalArgumentsChars).join("")}…`;
}

function formatDestinationOrigin(origin?: string): string | undefined {
  const trimmed = origin?.trim();
  if (!trimmed) return undefined;
  try {
    const parsed = new URL(trimmed);
    if (parsed.origin && parsed.origin !== "null") return parsed.origin;
  } catch {
    // 非标准 URL 原样保留，避免丢失审批展示信息。
  }
  return trimmed;
}

function describeRisk(riskLevel?: number): {
  riskLabel: string;
  riskTone: ApprovalRiskTone;
} {
  // 对应 tools.v1.ToolRiskLevel：1=READ_ONLY、2=WRITE、3=DANGEROUS。
  switch (riskLevel) {
    case 1:
      return { riskLabel: "只读", riskTone: "default" };
    case 2:
      return { riskLabel: "会改动数据", riskTone: "warning" };
    case 3:
      return { riskLabel: "危险", riskTone: "error" };
    default:
      return { riskLabel: "未分级", riskTone: "default" };
  }
}

export function getRunControl(
  view?: ConversationView,
): RunControlState | undefined {
  if (!view) return undefined;
  if (
    view.runStatus === RunStatus.WAITING_APPROVAL &&
    view.runId &&
    view.pendingApprovals.length > 0
  ) {
    return {
      kind: "waiting_approval",
      runId: view.runId,
      approvalIds: view.pendingApprovals.map((item) => item.approvalId),
      approvals: view.pendingApprovals.map((item) => {
        const callId = item.evaluation?.callId ?? "";
        const { riskLabel, riskTone } = describeRisk(
          item.evaluation?.riskLevel,
        );
        const summary: PendingApprovalSummary = {
          approvalId: item.approvalId,
          toolName:
            (callId && view.toolCallNames[callId]) ||
            item.evaluation?.toolSource?.originalName ||
            callId ||
            item.approvalId,
          riskLabel,
          riskTone,
        };
        const destinationOrigin = formatDestinationOrigin(
          item.evaluation?.destinationOrigin,
        );
        if (destinationOrigin) {
          summary.destinationOrigin = destinationOrigin;
        }
        const argumentsPreview = truncateApprovalArguments(
          callId ? view.toolCallArguments[callId] : undefined,
        );
        if (argumentsPreview) {
          summary.argumentsPreview = argumentsPreview;
        }
        return summary;
      }),
    };
  }
  if (view.runStatus === RunStatus.WAITING_CONTINUATION && view.runId) {
    return { kind: "waiting_continuation", runId: view.runId };
  }
  const stoppedOrInterrupted =
    view.lastRunStatus === RunStatus.STOPPED ||
    view.lastRunStatus === RunStatus.INTERRUPTED;
  if (
    !view.runId &&
    stoppedOrInterrupted &&
    view.lastRunId &&
    (view.unknownCalls.length > 0 ||
      view.pendingApprovals.length > 0 ||
      view.pendingToolCalls.length > 0)
  ) {
    return {
      kind: "needs_recovery",
      runId: view.lastRunId,
      unknownCalls: view.unknownCalls,
    };
  }
  return undefined;
}

function modelLabel(name = "", provider = "", ref?: ModelRef) {
  const model = name || ref?.modelId || "";
  const source = provider || ref?.providerId;
  return model && source ? model + " · " + source : model;
}

function toMessage(
  item: ConversationItem,
  continued = false,
  label = "",
): Message | undefined {
  if (item.content.case === "compaction") {
    return {
      id: item.id,
      user: false,
      compaction: true,
      text: item.content.value.summary,
    };
  }
  if (item.content.case === "thinking") {
    return item.content.value.text
      ? {
          id: item.id,
          user: false,
          thinking: true,
          text: item.content.value.text,
          status: item.status,
          incompleteReason: item.incompleteReason,
        }
      : undefined;
  }
  if (item.content.case !== "message") return;
  return {
    id: item.id,
    user: item.content.value.role === MessageRole.USER,
    continued,
    status: item.status,
    incompleteReason: item.incompleteReason,
    modelLabel:
      item.content.value.role === MessageRole.ASSISTANT
        ? label || modelLabel("", "", item.model)
        : undefined,
    text: item.content.value.content
      .map(({ content }) => (content.case === "text" ? content.value.text : ""))
      .join(""),
  };
}

export function fromSnapshot(
  snapshot: GetConversationResponse,
): ConversationView {
  const continuationIds = new Set(snapshot.continuationItemIds);
  const completedToolCalls = new Set<string>();
  for (const item of snapshot.items) {
    if (item.content.case === "toolResult" && item.content.value.callId) {
      completedToolCalls.add(item.content.value.callId);
    }
  }
  const currentRunId = snapshot.activeRunId || snapshot.lastRunId;
  const pendingToolCalls: string[] = [];
  const toolCallNames: Record<string, string> = {};
  const toolCallArguments: Record<string, string> = {};
  for (const item of snapshot.items) {
    if (item.content.case !== "toolCall") continue;
    const { callId, name } = item.content.value;
    if (!callId) continue;
    if (name) toolCallNames[callId] = name;
    const rawArgs = extractToolCallArguments(item.content.value);
    if (rawArgs) toolCallArguments[callId] = rawArgs;
    if (
      currentRunId &&
      snapshot.toolActivities[callId]?.runId === currentRunId &&
      !completedToolCalls.has(callId) &&
      !pendingToolCalls.includes(callId)
    ) {
      pendingToolCalls.push(callId);
    }
  }
  return {
    sequence: snapshot.lastSequence,
    messages: snapshot.items.flatMap((item) => {
      const message = toMessage(
        item,
        continuationIds.has(item.id),
        modelLabel(
          snapshot.answerModelNames[item.id],
          snapshot.answerProviderNames[item.id],
          item.model,
        ),
      );
      return message ? [message] : [];
    }),
    runId: snapshot.activeRunId,
    runStatus: snapshot.runStatus,
    compacting: snapshot.activeCompaction,
    lastRunStatus: snapshot.lastRun?.status ?? RunStatus.UNSPECIFIED,
    lastRunId: snapshot.lastRunId,
    pendingApprovals: snapshot.pendingApprovals,
    unknownCalls: snapshot.unknownCalls,
    pendingToolCalls,
    toolCallNames,
    toolCallArguments,
    error: snapshot.lastRun?.error?.message ?? "",
    compactionError: snapshot.compactionError?.message ?? "",
    thinkingLevels: snapshot.thinkingLevels,
    modelName: snapshot.modelName,
    model: snapshot.model,
    activeModelLabel: modelLabel(
      snapshot.activeModelName,
      snapshot.activeProviderName,
    ),
    branches: snapshot.branches,
    branchDamaged: snapshot.branchDamaged,
    revision: snapshot.viewRevision,
    retry: snapshot.activeRetry,
  };
}

export function applyEvent(
  view: ConversationView,
  record: ConversationEvent,
): ConversationView {
  const run =
    record.content.case === "run" ? record.content.value.event : undefined;
  if (record.type === "run_storage_failed" && run?.case === "error") {
    return {
      ...view,
      runId: "",
      compacting: false,
      retry: undefined,
      error: run.value.message,
    };
  }
  if (run?.case === "itemStarted" || run?.case === "itemDelta") {
    if (record.runId !== view.runId || record.sequence < view.sequence)
      return view;
    if (run.case === "itemStarted") return { ...view, retry: undefined };
  }
  if (record.content.case === "itemsSnapshot") {
    if (record.runId !== view.runId) return view;
    const messages = view.messages.filter((message) => !message.pending);
    const pending = record.content.value.items.flatMap((item) => {
      const message = toMessage(item, false, view.activeModelLabel);
      return message ? [message] : [];
    });
    const hasAnswer = pending.some(
      (message) => !message.thinking && !message.user && !!message.text,
    );
    for (const message of pending) {
      messages.push({
        ...message,
        pending: true,
        status: undefined,
        streaming: !!message.thinking && !hasAnswer,
      });
    }
    return { ...view, messages, retry: record.content.value.activeRetry };
  }
  if (run?.case === "itemDelta") {
    const { itemId, text, thinking } = run.value;
    const value = thinking || text;
    if (!value) return view;
    const hasItem = view.messages.some((item) => item.id === itemId);
    const messages = view.messages.map((item) => {
      if (item.id === itemId) return { ...item, text: item.text + value };
      if (text && item.thinking && item.streaming)
        return { ...item, streaming: false };
      return item;
    });
    if (!hasItem) {
      messages.push({
        id: itemId,
        user: false,
        text: value,
        pending: true,
        thinking: !!thinking,
        streaming: !!thinking,
        modelLabel: thinking ? undefined : view.activeModelLabel,
      });
    }
    return {
      ...view,
      retry: undefined,
      messages,
    };
  }
  if (record.sequence <= view.sequence) return view;
  const next = { ...view, sequence: record.sequence };
  if (record.content.case === "question" || run?.case === "runStarted") {
    next.runId = record.runId;
    next.compacting = run?.case === "runStarted" && run.value.isCompaction;
    if (!next.compacting) {
      next.runStatus = RunStatus.RUNNING;
      next.lastRunStatus = RunStatus.UNSPECIFIED;
      next.lastRunId = "";
      next.pendingApprovals = [];
      next.unknownCalls = [];
      next.pendingToolCalls = [];
      next.error = "";
    }
    next.compactionError = "";
    next.retry = undefined;
    next.activeModelLabel =
      run?.case === "runStarted"
        ? modelLabel(
            run.value.modelName,
            run.value.providerName,
            run.value.model,
          )
        : "";
  }
  if (run?.case === "itemInvalidated") {
    next.messages = view.messages.filter(
      (item) => !item.pending || item.id !== run.value.itemId,
    );
  }
  if (run?.case === "retryScheduled") next.retry = run.value;
  if (run?.case === "itemCompleted") {
    next.retry = undefined;
    if (run.value.content.case === "toolCall") {
      const { callId, name } = run.value.content.value;
      if (callId && name) {
        next.toolCallNames = { ...next.toolCallNames, [callId]: name };
      }
      const rawArgs = callId
        ? extractToolCallArguments(run.value.content.value)
        : "";
      if (callId && rawArgs) {
        next.toolCallArguments = {
          ...next.toolCallArguments,
          [callId]: rawArgs,
        };
      }
      if (
        callId &&
        next.runId &&
        record.runId === next.runId &&
        !next.pendingToolCalls.includes(callId)
      ) {
        next.pendingToolCalls = [...next.pendingToolCalls, callId];
      }
    } else if (
      run.value.content.case === "toolResult" &&
      run.value.content.value.callId
    ) {
      const doneCallId = run.value.content.value.callId;
      next.pendingToolCalls = next.pendingToolCalls.filter(
        (callId) => callId !== doneCallId,
      );
      next.unknownCalls = next.unknownCalls.filter(
        (callId) => callId !== doneCallId,
      );
      next.pendingApprovals = next.pendingApprovals.filter(
        (item) => item.evaluation?.callId !== doneCallId,
      );
    }
  }
  if (run?.case === "approvalRequested") {
    const approvalId = run.value.approvalId;
    if (
      approvalId &&
      !next.pendingApprovals.some((item) => item.approvalId === approvalId)
    ) {
      next.pendingApprovals = [
        ...next.pendingApprovals,
        {
          $typeName: "conversations.v1.PendingApproval",
          approvalId,
          evaluation: record.evaluation,
        },
      ];
    }
  }
  if (record.content.case === "approvalDecided") {
    const approvalId = record.content.value.approvalId;
    next.pendingApprovals = next.pendingApprovals.filter(
      (item) => item.approvalId !== approvalId,
    );
  }
  if (record.content.case === "runPaused") {
    next.runId = record.runId;
    next.runStatus = record.content.value.status;
    next.retry = undefined;
  }
  if (record.content.case === "runResumed") {
    next.runId = record.runId;
    next.runStatus = RunStatus.RUNNING;
    next.lastRunStatus = RunStatus.UNSPECIFIED;
    next.lastRunId = "";
    next.error = "";
    next.retry = undefined;
  }
  if (record.content.case === "toolResultUnknown") {
    const callId = record.content.value.callId;
    if (callId && !next.unknownCalls.includes(callId)) {
      next.unknownCalls = [...next.unknownCalls, callId];
    }
    next.pendingApprovals = next.pendingApprovals.filter(
      (item) => item.evaluation?.callId !== callId,
    );
  }
  if (record.content.case === "toolRecoveryDecided") {
    const callId = record.content.value.callId;
    next.unknownCalls = next.unknownCalls.filter((item) => item !== callId);
  }
  if (run?.case === "contextCompacted") {
    next.messages = [
      ...view.messages,
      { id: record.id, user: false, compaction: true, text: run.value.summary },
    ];
  }
  const item =
    record.content.case === "question"
      ? record.content.value.item
      : run?.case === "itemCompleted"
        ? run.value
        : undefined;
  const message =
    item &&
    toMessage(
      item,
      record.content.case === "question" &&
        record.content.value.type === QuestionType.CONTINUE,
      view.activeModelLabel,
    );
  if (message) {
    const index = next.messages.findIndex((entry) => entry.id === message.id);
    next.messages =
      index === -1
        ? [...next.messages, message]
        : next.messages.map((entry, position) =>
            position === index ? message : entry,
          );
  }
  if (run?.case === "runFinished") {
    next.messages = next.messages.filter((message) => !message.pending);
    next.runId = "";
    next.compacting = false;
    next.retry = undefined;
    if (run.value.isCompaction) {
      next.compactionError = run.value.error?.message ?? "";
    } else {
      next.runStatus = run.value.status;
      next.lastRunStatus = run.value.status;
      next.lastRunId = record.runId;
      next.error = run.value.error?.message ?? "";
    }
  }
  return next;
}

type ConversationAction =
  | { kind: "ask"; text: string; thinkingLevel: string }
  | { kind: "stop"; runId: string }
  | { kind: "continue"; thinkingLevel: string }
  | { kind: "edit"; itemId: string; text: string; thinkingLevel: string }
  | ({ kind: "regenerate"; thinkingLevel: string } & (
      { itemId: string } | { runId: string }
    ))
  | { kind: "branch"; leafEventId: string }
  | { kind: "model"; model: ModelRef }
  | { kind: "compact" }
  | {
      kind: "decideApprovals";
      runId: string;
      approved: boolean;
      approvalIds: string[];
    }
  | { kind: "extend"; runId: string }
  | {
      kind: "resume";
      runId: string;
      action?: "RECOVERY_ACTION_SKIP" | "RECOVERY_ACTION_RETRY";
      unknownCalls: string[];
    };

function isMissingConversation(error: unknown) {
  return error instanceof ApiError && error.status === 404;
}

export function useConversation(
  id: string,
  onListChange: (event?: ConversationListEvent) => void,
  onMissing: () => void,
) {
  const [view, setView] = useState<ConversationView>();
  const [loadError, setLoadError] = useState("");
  const [starting, setStarting] = useState(false);
  const [reload, setReload] = useState(0);
  const [disconnected, setDisconnected] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const refreshRequest = useRef<AbortController>(null);
  const refreshCapabilities = useCallback(async () => {
    refreshRequest.current?.abort();
    const abort = new AbortController();
    refreshRequest.current = abort;
    try {
      const { thinkingLevels, modelName, model, viewRevision } =
        await api.getConversation(id, abort.signal);
      if (!abort.signal.aborted) {
        setView((current) =>
          current?.revision === viewRevision
            ? { ...current, thinkingLevels, modelName, model }
            : current,
        );
      }
    } catch (error: unknown) {
      if (!abort.signal.aborted && isMissingConversation(error)) onMissing();
      // 暂时无法读取时保留已载入的会话。
    }
  }, [id, onMissing]);
  const mutation = useMutation({
    mutationFn: async (action: ConversationAction) => {
      const viewRevision = view?.revision;
      switch (action.kind) {
        case "ask":
          await api.ask(id, {
            text: action.text,
            thinkingLevel: action.thinkingLevel,
            viewRevision,
          });
          break;
        case "stop": {
          await api.stopRun(id, action.runId);
          const snapshot = await api.getConversation(id);
          // 正常在线时可能已经收到更新的 SSE，保留更新的视图。
          setView((current) =>
            !snapshot.activeRunId &&
            (!current ||
              (snapshot.viewRevision === current.revision &&
                snapshot.lastSequence > current.sequence))
              ? fromSnapshot(snapshot)
              : current,
          );
          break;
        }
        case "continue":
          await api.continueRun(id, {
            thinkingLevel: action.thinkingLevel,
            viewRevision,
          });
          break;
        case "edit":
        case "regenerate": {
          const { kind, ...data } = action;
          await api.fork(id, kind, { ...data, viewRevision });
          break;
        }
        case "branch":
          await api.switchBranch(id, {
            leafEventId: action.leafEventId,
            viewRevision,
          });
          break;
        case "model":
          await api.setModel(id, action.model, viewRevision);
          break;
        case "compact":
          await api.compact(id, { viewRevision });
          break;
        case "decideApprovals":
          await api.decideApprovals(id, action.runId, {
            viewRevision,
            decisions: action.approvalIds.map((approvalId) => ({
              approvalId,
              approved: action.approved,
            })),
          });
          break;
        case "extend":
          await api.extendRun(id, action.runId, { viewRevision });
          break;
        case "resume":
          await api.resumeRun(id, action.runId, {
            viewRevision,
            choices: action.action
              ? action.unknownCalls.map((callId) => ({
                  callId,
                  action: action.action,
                }))
              : [],
          });
          break;
      }
    },
    onError: (error) => {
      if (
        error instanceof ApiError &&
        error.errorCode === "CONVERSATION_NOT_FOUND"
      )
        onMissing();
      if (
        error instanceof ApiError &&
        error.status === 422 &&
        error.errorCode === "MODEL_INVALID_REQUEST"
      ) {
        void refreshCapabilities();
      }
    },
  });

  useEffect(() => {
    const abort = new AbortController();
    let unsubscribe: (() => void) | undefined;
    let retry: ReturnType<typeof setTimeout> | undefined;
    const load = async (replaceView: boolean, startupRetries = 0) => {
      try {
        const snapshot = await api.getConversation(id, abort.signal);
        if (abort.signal.aborted) return;
        setView(fromSnapshot(snapshot));
        setLoadError("");
        setStarting(false);
        setRefreshing(false);
        unsubscribe = api.subscribeConversation(
          id,
          snapshot.lastSequence,
          snapshot.viewRevision,
          {
            onOpen: () => {
              setDisconnected(false);
              onListChange();
            },
            onEvent: (event) =>
              setView((current) => current && applyEvent(current, event)),
            onDisconnect: (closed) => {
              setDisconnected(true);
              // EventSource 不公开 HTTP 状态，流关闭时检查详情是否已删除。
              if (closed) void refreshCapabilities();
            },
            onListChange: (event) => {
              onListChange(event);
              if (
                event.type === ConversationListEventType.INDEX_SYNC_FAILED &&
                event.conversationId === id
              ) {
                void refreshCapabilities();
              }
            },
            onViewChange: () => {
              unsubscribe?.();
              setRefreshing(true);
              void load(true);
            },
          },
        );
      } catch (error) {
        if (abort.signal.aborted) return;
        if (isMissingConversation(error)) {
          onMissing();
          return;
        }
        if (isServiceUnavailable(error)) {
          if (startupRetries < maxStartupRetries) {
            setStarting(true);
            retry = setTimeout(
              () => void load(replaceView, startupRetries + 1),
              startupRetryIntervalMs,
            );
            return;
          }
        } else if (replaceView) {
          setStarting(false);
          setDisconnected(true);
          retry = setTimeout(() => void load(true), 1000);
          return;
        }
        setStarting(false);
        setLoadError(error instanceof Error ? error.message : "无法读取会话");
      }
    };
    void load(false);
    window.addEventListener("focus", refreshCapabilities);
    return () => {
      abort.abort();
      clearTimeout(retry);
      refreshRequest.current?.abort();
      window.removeEventListener("focus", refreshCapabilities);
      unsubscribe?.();
    };
  }, [id, onListChange, onMissing, refreshCapabilities, reload]);

  return {
    view,
    loadError,
    starting,
    disconnected,
    refreshing,
    mutation,
    retryLoad: () => {
      setLoadError("");
      setReload((previous) => previous + 1);
    },
  };
}
