import { createContext } from "react";
import type { OpenExternalLinkRequestJson } from "@qisheng/proto/desktop/v1/external_link_pb";
import { request } from "./http-client";

/** 外壳根据已认证的登录会话设置客户端类型。 */
export const DesktopClientContext = createContext(false);

/** 在点击事件中调用，以便浏览器在用户手势内打开标签页。 */
export async function openExternalLink(
  url: URL,
  desktop: boolean,
): Promise<void> {
  if (!desktop) {
    window.open(url.href, "_blank", "noopener,noreferrer");
    return;
  }

  const body: OpenExternalLinkRequestJson = { url: url.href };
  await request("/api/desktop/open-external", null, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}
