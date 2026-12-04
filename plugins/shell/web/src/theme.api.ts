import {
  GetThemePreferenceResponseSchema,
  type UpdateThemePreferenceRequestJson,
} from "@qisheng/proto/shell/v1/theme_preference_pb";
import type { ClientKind } from "@qisheng/proto/common/v1/requester_pb";
import { request, type ThemePreference } from "@qisheng/ui-sdk";

const THEME_PREFERENCE_PATH = "/api/shell/theme-preference";

export async function getThemePreference(
  signal: AbortSignal,
): Promise<{ preference: ThemePreference; client: ClientKind }> {
  const { preference, client } = await request(
    THEME_PREFERENCE_PATH,
    GetThemePreferenceResponseSchema,
    { signal },
  );
  if (
    preference === "system" ||
    preference === "light" ||
    preference === "dark"
  )
    return { preference, client };
  throw new Error("服务返回了无效的主题偏好");
}

export function updateThemePreference(
  preference: ThemePreference,
): Promise<void> {
  const body: UpdateThemePreferenceRequestJson = { preference };
  return request(THEME_PREFERENCE_PATH, null, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}
