import { fromJson, type JsonValue } from "@bufbuild/protobuf";
import {
  AskResponseSchema,
  ConversationEventSchema,
  ConversationListEventSchema,
  ContinueResponseSchema,
  CreateConversationResponseSchema,
  GetConversationResponseSchema,
  ListConversationsResponseSchema,
  type AskRequestJson,
  type ContinueRequestJson,
  type ConversationEvent,
  type ConversationListEvent,
  type RenameConversationRequestJson,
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

export function renameConversation(
  id: string,
  data: RenameConversationRequestJson,
) {
  return request(path + "/" + encodeURIComponent(id), null, {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(data),
  });
}

export function deleteConversation(id: string) {
  return request(path + "/" + encodeURIComponent(id), null, {
    method: "DELETE",
  });
}

export function restoreConversation(id: string) {
  return request(path + "/" + encodeURIComponent(id) + "/restore", null, {
    method: "POST",
  });
}

export function conversationExportURL(id: string) {
  return path + "/" + encodeURIComponent(id) + "/export";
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
  after: bigint,
  callbacks: {
    onOpen: () => void;
    onEvent: (event: ConversationEvent) => void;
    onDisconnect: (closed: boolean) => void;
    onListChange: (event: ConversationListEvent) => void;
  },
) {
  return subscribeEvents({
    url: (lastId) =>
      path +
      "/" +
      encodeURIComponent(id) +
      "/events?after=" +
      (lastId || after),
    names: [
      "question",
      "run_started",
      "item_started",
      "item_delta",
      "item_invalidated",
      "item_completed",
      "retry_scheduled",
      "items_snapshot",
      "run_finished",
      "run_storage_failed",
      "conversation_list_changed",
    ],
    onOpen: callbacks.onOpen,
    onDisconnect: callbacks.onDisconnect,
    onData: (type, data) => {
      if (type === "conversation_list_changed") {
        callbacks.onListChange(readListChange(data));
        return;
      }
      callbacks.onEvent(
        fromJson(ConversationEventSchema, data, { ignoreUnknownFields: true }),
      );
    },
  });
}

export function subscribeConversationList(
  onChange: (event?: ConversationListEvent) => void,
) {
  return subscribeEvents({
    url: () => path + "/events",
    names: ["conversation_list_changed"],
    onOpen: onChange,
    onData: (_, data) => onChange(readListChange(data)),
  });
}

function readListChange(data: JsonValue) {
  return fromJson(ConversationListEventSchema, data, {
    ignoreUnknownFields: true,
  });
}

interface EventSubscription {
  url: (lastId: string) => string;
  names: string[];
  onOpen: () => void;
  onDisconnect?: (closed: boolean) => void;
  onData: (type: string, data: JsonValue) => void;
}

function subscribeEvents(subscription: EventSubscription) {
  let source: EventSource;
  let lastId = "";
  let retry: ReturnType<typeof setTimeout> | undefined;
  const reconnect = () => {
    source.close();
    retry = setTimeout(connect, 1000);
  };
  const connect = () => {
    source = new EventSource(subscription.url(lastId));
    source.onopen = subscription.onOpen;
    source.onerror = (event) => {
      // “error” 业务事件由运行结束事件统一展示。
      if (event instanceof MessageEvent) return;
      // 正常断线由浏览器携带 Last-Event-ID 重连，流被关闭时重新订阅。
      const closed = source.readyState === EventSource.CLOSED;
      subscription.onDisconnect?.(closed);
      if (closed) reconnect();
    };
    const receive = (event: MessageEvent<string>) => {
      try {
        subscription.onData(event.type, JSON.parse(event.data));
        if (event.lastEventId) lastId = event.lastEventId;
      } catch {
        subscription.onDisconnect?.(false);
        reconnect();
      }
    };
    for (const name of subscription.names) {
      source.addEventListener(name, receive);
    }
  };
  connect();
  return () => {
    clearTimeout(retry);
    source.close();
  };
}
