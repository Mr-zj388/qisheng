import { ApiError } from "@qisheng/ui-sdk";
import { QueryClient } from "@tanstack/react-query";
import { expect, test, vi } from "vitest";
import { conversationReadRetries } from "./conversation-startup";

test("会话服务返回四次启动中的 503 后仍以短间隔重试", async () => {
  vi.useFakeTimers();
  const client = new QueryClient();
  try {
    const unavailable = new ApiError(
      "插件暂不可用",
      "SERVICE_UNAVAILABLE",
      503,
    );
    const read = vi.fn();
    for (let attempt = 0; attempt < 4; attempt++) {
      read.mockRejectedValueOnce(unavailable);
    }
    read.mockResolvedValueOnce([]);
    const settled = vi.fn();
    void client
      .fetchQuery({
        queryKey: ["conversations"],
        queryFn: read,
        ...conversationReadRetries,
      })
      .then(settled, settled);

    // 默认指数退避在 3.5 秒内只会发出三次请求。
    await vi.advanceTimersByTimeAsync(3500);
    expect(read).toHaveBeenCalledTimes(5);
    expect(settled).toHaveBeenCalledExactlyOnceWith([]);
  } finally {
    client.clear();
    vi.useRealTimers();
  }
});
