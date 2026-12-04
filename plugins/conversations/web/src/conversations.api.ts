import { fromJson, type JsonValue } from "@bufbuild/protobuf";
import {
  AskResponseSchema,
  ConversationEventSchema,
  ContinueResponseSchema,
  CreateConversationResponseSchema,
  GetConversationResponseSchema,
  ListConversationsResponseSchema,
  type AskRequestJson,
  type ContinueRequestJson,
  type ConversationEvent,
} from "@qisheng/proto/conversations/v1/conversations_pb";
import { request } from "@qisheng/ui-sdk";

const path = "/api/conversations";

export function listConversations(cursor: string, signal: AbortSignal) {
  return request(
    cursor ? path + "?cursor=" + encodeURIComponent(cursor) : path,
    ListConversationsResponseSchema,
    { signal },
  );
}

export function createConversation() {
  return request(path, CreateConversationResponseSchema, { method: "POST" });
}

export function getConversation(id: string, signal?: AbortSignal) {
  return request(
    path + "/" + encodeURIComponent(id),
    GetConversationResponseSchema,
    { signal },
  );
}

export function ask(id: string, data: AskRequestJson) {
  return request(
    path + "/" + encodeURIComponent(id) + "/ask",
    AskResponseSchema,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(data),
    },
  );
}

export function stopRun(id: string, runId: string) {
  return request(
    path +
      "/" +
      encodeURIComponent(id) +
      "/runs/" +
      encodeURIComponent(runId) +
      "/stop",
    null,
    { method: "POST" },
  );
}

export function continueRun(id: string, data: ContinueRequestJson) {
  return request(
    path + "/" + encodeURIComponent(id) + "/continue",
    ContinueResponseSchema,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(data),
    },
  );
}

export function subscribeConversation(
  id: string,
  onOpen: () => void,
  onEvent: (event: ConversationEvent) => void,
  onDisconnect: () => void,
) {
  const source = new EventSource(
    path + "/" + encodeURIComponent(id) + "/events",
  );
  source.onopen = onOpen;
  source.onerror = (event) => {
    // “error” 业务事件由运行结束事件统一展示。
    if (event instanceof MessageEvent) return;
    source.close();
    onDisconnect();
  };
  const receive = (event: MessageEvent<string>) => {
    try {
      const data: JsonValue = JSON.parse(event.data);
      onEvent(
        fromJson(ConversationEventSchema, data, { ignoreUnknownFields: true }),
      );
    } catch {
      source.close();
      onDisconnect();
    }
  };
  for (const name of [
    "question",
    "run_started",
    "item_started",
    "item_delta",
    "item_completed",
    "item_invalidated",
    "retry_scheduled",
    "run_finished",
    "run_storage_failed",
  ]) {
    source.addEventListener(name, receive);
  }
  return () => source.close();
}
