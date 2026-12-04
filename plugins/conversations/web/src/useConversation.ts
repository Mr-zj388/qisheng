import {
  QuestionType,
  type ConversationEvent,
  type GetConversationResponse,
} from "@qisheng/proto/conversations/v1/conversations_pb";
import {
  IncompleteReason,
  ItemStatus,
  MessageRole,
  type ConversationItem,
} from "@qisheng/proto/common/v1/conversation_item_pb";
import {
  RunStatus,
  type RetryScheduled,
} from "@qisheng/proto/common/v1/run_event_pb";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { ApiError } from "@qisheng/ui-sdk";
import { useCallback, useEffect, useRef, useState } from "react";
import * as api from "./conversations.api";

export const conversationListKey = ["conversations", "list"];

interface Message {
  id: string;
  user: boolean;
  text: string;
  continued?: boolean;
  status?: ItemStatus;
  incompleteReason?: IncompleteReason;
}

interface ConversationView {
  sequence: bigint;
  messages: Message[];
  runId: string;
  lastRunStatus: RunStatus;
  error: string;
  thinkingLevels: string[];
  modelName: string;
  retry?: RetryScheduled;
}

function toMessage(
  item: ConversationItem,
  continued = false,
): Message | undefined {
  if (item.content.case !== "message") return;
  return {
    id: item.id,
    user: item.content.value.role === MessageRole.USER,
    continued,
    status: item.status,
    incompleteReason: item.incompleteReason,
    text: item.content.value.content
      .map(({ content }) => (content.case === "text" ? content.value.text : ""))
      .join(""),
  };
}

function fromSnapshot(snapshot: GetConversationResponse): ConversationView {
  const continuationIds = new Set(snapshot.continuationItemIds);
  return {
    sequence: snapshot.lastSequence,
    messages: snapshot.items.flatMap((item) => {
      const message = toMessage(item, continuationIds.has(item.id));
      return message ? [message] : [];
    }),
    runId: snapshot.activeRunId,
    lastRunStatus: snapshot.lastRun?.status ?? RunStatus.UNSPECIFIED,
    error: snapshot.lastRun?.error?.message ?? "",
    thinkingLevels: snapshot.thinkingLevels,
    modelName: snapshot.modelName,
    retry: snapshot.activeRetry,
  };
}

function applyEvent(
  view: ConversationView,
  record: ConversationEvent,
): ConversationView {
  const run =
    record.content.case === "run" ? record.content.value.event : undefined;
  if (record.type === "run_storage_failed" && run?.case === "error") {
    return { ...view, runId: "", retry: undefined, error: run.value.message };
  }
  if (run?.case === "itemStarted" || run?.case === "itemDelta") {
    if (record.runId !== view.runId || record.sequence < view.sequence)
      return view;
    if (run.case === "itemStarted") return { ...view, retry: undefined };
  }
  if (run?.case === "itemDelta") {
    const { itemId, text } = run.value;
    const current = view.messages.find((item) => item.id === itemId);
    return {
      ...view,
      retry: undefined,
      messages: current
        ? view.messages.map((item) =>
            item === current ? { ...item, text: item.text + text } : item,
          )
        : [...view.messages, { id: itemId, user: false, text }],
    };
  }
  if (record.sequence <= view.sequence) return view;
  const next = { ...view, sequence: record.sequence };
  if (record.content.case === "question" || run?.case === "runStarted") {
    next.runId = record.runId;
    next.lastRunStatus = RunStatus.UNSPECIFIED;
    next.error = "";
    next.retry = undefined;
  }
  if (run?.case === "itemInvalidated") {
    next.messages = view.messages.filter(({ id }) => id !== run.value.itemId);
  }
  if (run?.case === "retryScheduled") next.retry = run.value;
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
    next.runId = "";
    next.retry = undefined;
    next.lastRunStatus = run.value.status;
    next.error = run.value.error?.message ?? "";
  }
  return next;
}

type ConversationAction =
  | { kind: "ask"; text: string; thinkingLevel: string }
  | { kind: "stop"; runId: string }
  | { kind: "continue"; thinkingLevel: string };

export function useConversation(id: string) {
  const client = useQueryClient();
  const [view, setView] = useState<ConversationView>();
  const [loadError, setLoadError] = useState("");
  const [disconnected, setDisconnected] = useState(false);
  const refreshRequest = useRef<AbortController>(null);
  const refreshCapabilities = useCallback(async () => {
    refreshRequest.current?.abort();
    const abort = new AbortController();
    refreshRequest.current = abort;
    try {
      const { thinkingLevels, modelName } = await api.getConversation(
        id,
        abort.signal,
      );
      if (!abort.signal.aborted) {
        setView(
          (current) => current && { ...current, thinkingLevels, modelName },
        );
      }
    } catch {
      // 保留已载入的会话。下次聚焦或提交失败时重新读取能力。
    }
  }, [id]);
  const mutation = useMutation({
    mutationFn: async (action: ConversationAction) => {
      switch (action.kind) {
        case "ask":
          await api.ask(id, {
            text: action.text,
            thinkingLevel: action.thinkingLevel,
          });
          break;
        case "stop": {
          await api.stopRun(id, action.runId);
          void client.invalidateQueries({ queryKey: conversationListKey });
          const snapshot = await api.getConversation(id);
          // 正常在线时可能已经收到更新的 SSE，保留更新的视图。
          setView((current) =>
            !current || snapshot.lastSequence > current.sequence
              ? fromSnapshot(snapshot)
              : current,
          );
          break;
        }
        case "continue":
          await api.continueRun(id, { thinkingLevel: action.thinkingLevel });
          break;
      }
    },
    onError: (error) => {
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
    let loading = false;
    let buffered: ConversationEvent[] | undefined = [];
    const load = () => {
      if (loading) return;
      loading = true;
      void api
        .getConversation(id, abort.signal)
        .then((snapshot) => {
          if (abort.signal.aborted) return;
          setView((buffered ?? []).reduce(applyEvent, fromSnapshot(snapshot)));
          buffered = undefined;
        })
        .catch((error: unknown) => {
          if (!abort.signal.aborted) {
            setLoadError(
              error instanceof Error ? error.message : "无法读取会话",
            );
          }
        });
    };
    const unsubscribe = api.subscribeConversation(
      id,
      load,
      (event) => {
        if (buffered) buffered.push(event);
        else setView((current) => current && applyEvent(current, event));
        if (event.type === "run_finished") {
          void client.invalidateQueries({ queryKey: conversationListKey });
        }
      },
      () => {
        setDisconnected(true);
        load();
      },
    );
    window.addEventListener("focus", refreshCapabilities);
    return () => {
      abort.abort();
      refreshRequest.current?.abort();
      window.removeEventListener("focus", refreshCapabilities);
      unsubscribe();
    };
  }, [client, id, refreshCapabilities]);

  return { view, loadError, disconnected, mutation };
}
