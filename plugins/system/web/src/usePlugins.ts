import { ApiError } from "@qisheng/ui-sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { listPlugins, watchPluginChanges } from "./plugins.api";

const queryKey = ["system", "plugins"];
const reconnectDelayMs = 1000;

export function usePlugins() {
  const queryClient = useQueryClient();
  const [connection, setConnection] = useState<
    "connecting" | "connected" | "reconnecting" | "closed"
  >("connecting");
  const query = useQuery({
    queryKey,
    queryFn: ({ signal }) => listPlugins(signal),
    retry: (count, error) =>
      !(error instanceof ApiError && error.status === 401) && count < 2,
  });
  const { refetch } = query;
  const hasSnapshot = query.data !== undefined;

  useEffect(() => {
    if (!hasSnapshot) return;

    let source: EventSource;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let disposed = false;
    let reconnecting = false;

    function connect(after: bigint) {
      source = watchPluginChanges(after, () => void refetch());
      source.onopen = () => {
        setConnection("connected");
        if (reconnecting) void refetch();
        reconnecting = false;
      };
      source.onerror = () => {
        reconnecting = true;
        setConnection("reconnecting");
        // 浏览器会自行处理普通断线，并在续传时带上 Last-Event-ID。
        if (source.readyState !== EventSource.CLOSED) return;
        timer = setTimeout(async () => {
          // 连接被终止时用新快照的游标重订阅，旧游标可能属于上一次内核运行。
          const { data, error } = await refetch();
          if (disposed) return;
          if (error instanceof ApiError && error.status === 401) {
            setConnection("closed");
            return;
          }
          connect(data?.lastSequence ?? 0n);
        }, reconnectDelayMs);
      };
    }

    const cached = queryClient.getQueryData<typeof query.data>(queryKey);
    connect(cached?.lastSequence ?? 0n);
    return () => {
      disposed = true;
      clearTimeout(timer);
      source.close();
    };
  }, [hasSnapshot, queryClient, refetch]);

  return { query, connection };
}
