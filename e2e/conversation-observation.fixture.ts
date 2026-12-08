import type { Page } from "@playwright/test";

interface ConversationObservation {
  timestamp: string;
  event: string;
  status?: number;
  change?: "renamed";
}

export async function observeConversationEvents(page: Page, detailURL: URL) {
  const path = "/api" + detailURL.pathname + "/events";
  const conversationId = detailURL.pathname.split("/").at(-1);
  const observations: ConversationObservation[] = [];
  const streams = new Set<string>();
  const session = await page.context().newCDPSession(page);
  session.on("Network.responseReceived", ({ requestId, response, type }) => {
    if (type !== "EventSource") return;
    const url = new URL(response.url);
    if (url.origin !== detailURL.origin || url.pathname !== path) return;
    streams.add(requestId);
    observations.push({
      timestamp: new Date().toISOString(),
      event: "EventSource.response",
      status: response.status,
    });
  });
  session.on(
    "Network.eventSourceMessageReceived",
    ({ requestId, eventName, data }) => {
      if (!streams.has(requestId) || eventName !== "conversation_list_changed")
        return;
      let change: unknown;
      try {
        change = JSON.parse(data);
      } catch {
        // 对端收到非 JSON 消息时仍记下事件到达时间。
        change = null;
      }
      const renamed =
        typeof change === "object" &&
        change !== null &&
        "type" in change &&
        change.type === "CONVERSATION_LIST_EVENT_TYPE_RENAMED" &&
        "conversationId" in change &&
        change.conversationId === conversationId;
      observations.push({
        timestamp: new Date().toISOString(),
        event: eventName,
        change: renamed ? "renamed" : undefined,
      });
    },
  );
  await session.send("Network.enable");
  return observations;
}
