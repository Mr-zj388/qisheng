import {
  Alert,
  Button,
  Card,
  Flex,
  Input,
  Select,
  Typography,
  theme,
} from "antd";
import { ItemStatus } from "@qisheng/proto/common/v1/conversation_item_pb";
import { RunStatus } from "@qisheng/proto/common/v1/run_event_pb";
import {
  useInfiniteQuery,
  useMutation,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { ConversationMessages } from "./ConversationMessages";
import * as api from "./conversations.api";
import { conversationListKey, useConversation } from "./useConversation";

export function ConversationPage() {
  const { conversationId } = useParams();
  const navigate = useNavigate();
  const client = useQueryClient();
  const { token } = theme.useToken();
  const refreshList = useCallback(() => {
    // 列表首次读取可能早于订阅建立，重新读取以覆盖这段间隔。
    void client
      .cancelQueries({ queryKey: conversationListKey })
      .then(() => client.invalidateQueries({ queryKey: conversationListKey }));
  }, [client]);
  useEffect(() => {
    if (!conversationId) return api.subscribeConversationList(refreshList);
  }, [conversationId, refreshList]);
  const list = useInfiniteQuery({
    queryKey: conversationListKey,
    initialPageParam: "",
    queryFn: ({ pageParam, signal }) =>
      api.listConversations(pageParam, signal),
    getNextPageParam: (last) => last.nextCursor || undefined,
  });
  const create = useMutation({
    mutationFn: api.createConversation,
    onSuccess: (result) => {
      const id = result.conversation?.metadata?.id;
      if (id) void navigate("/conversations/" + id);
      void client.invalidateQueries({ queryKey: conversationListKey });
    },
  });

  return (
    <>
      <Typography.Title level={1}>会话</Typography.Title>
      <Flex gap="large" align="flex-start" wrap>
        <Card size="small" style={{ width: "min(100%, 14rem)" }}>
          <Flex vertical gap="small">
            <Button
              type="primary"
              loading={create.isPending}
              disabled={list.isPending}
              onClick={() => create.mutate()}
            >
              新建会话
            </Button>
            {(create.error || list.error) && (
              <Alert
                type="error"
                title={(create.error ?? list.error)?.message}
              />
            )}
            <Flex vertical gap="small" role="navigation" aria-label="会话列表">
              {list.data?.pages
                .flatMap((page) => page.items)
                .map((item) => {
                  const id = item.metadata?.id;
                  return (
                    <Link
                      key={id}
                      to={"/conversations/" + id}
                      aria-current={id === conversationId ? "page" : undefined}
                      style={{
                        color:
                          id === conversationId
                            ? token.colorPrimaryText
                            : token.colorText,
                        background:
                          id === conversationId
                            ? token.colorPrimaryBg
                            : undefined,
                        borderRadius: token.borderRadius,
                        padding: token.paddingXS,
                      }}
                    >
                      {item.title || "日常会话"}
                      <br />
                      <Typography.Text type="secondary">
                        {new Date(item.createdAt).toLocaleString()}
                      </Typography.Text>
                    </Link>
                  );
                })}
              {list.hasNextPage && (
                <Button
                  loading={list.isFetchingNextPage}
                  onClick={() => void list.fetchNextPage()}
                >
                  加载更多
                </Button>
              )}
            </Flex>
          </Flex>
        </Card>
        <div style={{ flex: "1 1 20rem", minWidth: 0 }}>
          {conversationId ? (
            <ConversationPanel
              key={conversationId}
              id={conversationId}
              onListChange={refreshList}
            />
          ) : (
            <Card>新建会话或从侧栏打开已有会话。</Card>
          )}
        </div>
      </Flex>
    </>
  );
}

function ConversationPanel({
  id,
  onListChange,
}: {
  id: string;
  onListChange: () => void;
}) {
  const { view, loadError, disconnected, mutation } = useConversation(
    id,
    onListChange,
  );
  const [text, setText] = useState("");
  const [thinking, setThinking] = useState("");
  const pending = mutation.isPending || Boolean(view?.runId);
  const thinkingLevel = view?.thinkingLevels.includes(thinking) ? thinking : "";
  const stopping = mutation.isPending && mutation.variables?.kind === "stop";
  const submitting = mutation.isPending && mutation.variables?.kind === "ask";
  const canContinue =
    view?.lastRunStatus === RunStatus.STOPPED ||
    view?.lastRunStatus === RunStatus.INTERRUPTED;
  const runNotice =
    canContinue &&
    (view.lastRunStatus === RunStatus.STOPPED ||
      view.messages.at(-1)?.status !== ItemStatus.INCOMPLETE)
      ? view.lastRunStatus === RunStatus.INTERRUPTED
        ? "已中断"
        : "已停止"
      : undefined;

  if (loadError) return <Alert type="error" title={loadError} />;

  return (
    <Flex vertical gap="middle">
      <ConversationMessages
        messages={view?.messages}
        pendingLabel={
          pending
            ? view?.retry
              ? `重新连接 ${view.retry.attempt}/${view.retry.maxAttempts}`
              : "正在生成回答…"
            : undefined
        }
        runNotice={runNotice}
        hasActiveRun={Boolean(view?.runId)}
      />
      {(mutation.error?.message || view?.error || disconnected) && (
        <Alert
          role="alert"
          type="error"
          title={
            mutation.error?.message ||
            view?.error ||
            "会话实时连接已断开，正在重新连接。"
          }
        />
      )}
      <form
        onSubmit={(event) => {
          event.preventDefault();
          if (!view || pending || disconnected || !text.trim()) return;
          mutation.mutate(
            { kind: "ask", text, thinkingLevel },
            { onSuccess: () => setText("") },
          );
        }}
      >
        <Flex vertical gap="small" align="flex-end">
          <Input.TextArea
            aria-label="提问"
            placeholder="输入你的问题"
            value={text}
            onChange={(event) => setText(event.target.value)}
            rows={3}
            disabled={pending}
          />
          <Flex gap="small" align="center" wrap>
            {submitting && (
              <Typography.Text type="secondary" role="status">
                正在提交提问…
              </Typography.Text>
            )}
            {view?.modelName && (
              <Typography.Text type="secondary">
                {view.modelName}
              </Typography.Text>
            )}
            {!!view?.thinkingLevels.length && (
              <Select
                aria-label="思考档位"
                value={thinkingLevel}
                disabled={pending}
                onChange={setThinking}
                options={[
                  { value: "", label: "默认思考档位" },
                  ...view.thinkingLevels.map((value) => ({
                    value,
                    label:
                      value === "none" || value === "off" ? "关闭思考" : value,
                  })),
                ]}
              />
            )}
            {canContinue && !pending && !disconnected && (
              <Button
                autoInsertSpace={false}
                onClick={() =>
                  mutation.mutate({ kind: "continue", thinkingLevel })
                }
              >
                继续
              </Button>
            )}
            {view?.runId ? (
              <Button
                autoInsertSpace={false}
                loading={stopping}
                disabled={mutation.isPending}
                onClick={() =>
                  mutation.mutate({ kind: "stop", runId: view.runId })
                }
              >
                停止
              </Button>
            ) : (
              <Button
                htmlType="submit"
                autoInsertSpace={false}
                type="primary"
                disabled={!view || pending || disconnected || !text.trim()}
              >
                发送
              </Button>
            )}
          </Flex>
        </Flex>
      </form>
    </Flex>
  );
}
