import { Alert, Button, Card, Flex, Input, Select, Typography } from "antd";
import { ItemStatus } from "@qisheng/proto/common/v1/conversation_item_pb";
import { RunStatus } from "@qisheng/proto/common/v1/run_event_pb";
import {
  ConversationListEventType,
  type ConversationListEvent,
} from "@qisheng/proto/conversations/v1/conversations_pb";
import {
  useInfiniteQuery,
  useMutation,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useEffect, useState } from "react";
import { useLocation, useNavigate, useParams } from "react-router";
import { ConversationBranches, RegenerateAnswer } from "./ConversationBranches";
import { ConversationMessages } from "./ConversationMessages";
import { ConversationModelPicker, modelKey } from "./ConversationModelPicker";
import * as api from "./conversations.api";
import { ConversationSidebarItems } from "./ConversationSidebarItems";
import { conversationListKey, useConversation } from "./useConversation";

export function ConversationPage() {
  const { conversationId } = useParams();
  const navigate = useNavigate();
  const location = useLocation();
  const client = useQueryClient();
  const [indexSyncFailed, setIndexSyncFailed] = useState(false);
  const refreshList = useCallback(() => {
    // 列表首次读取可能早于订阅建立，重新读取以覆盖这段间隔。
    void client
      .cancelQueries({ queryKey: conversationListKey })
      .then(() => client.invalidateQueries({ queryKey: conversationListKey }));
  }, [client]);
  const leaveUnavailable = useCallback(() => {
    void navigate("/conversations", {
      replace: true,
      state: { unavailableConversation: true },
    });
  }, [navigate]);
  const onListChange = useCallback(
    (event?: ConversationListEvent) => {
      if (event?.type === ConversationListEventType.INDEX_SYNC_FAILED) {
        setIndexSyncFailed(true);
      } else if (
        event?.type === ConversationListEventType.DELETED &&
        event.conversationId === conversationId
      ) {
        leaveUnavailable();
      }
      refreshList();
    },
    [conversationId, leaveUnavailable, refreshList],
  );
  useEffect(() => {
    if (!conversationId) return api.subscribeConversationList(onListChange);
  }, [conversationId, onListChange]);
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
      {!conversationId && location.state?.unavailableConversation === true && (
        <Alert type="info" title="会话已删除或无法打开" />
      )}
      {indexSyncFailed && (
        <Alert
          type="warning"
          title="会话列表同步失败，列表可能滞后。可以重试删除或撤销，或重启工作台。"
          closable={{ afterClose: () => setIndexSyncFailed(false) }}
        />
      )}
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
              <ConversationSidebarItems
                items={list.data?.pages.flatMap((page) => page.items) ?? []}
                selectedId={conversationId}
                onChange={refreshList}
                onDelete={(id) => {
                  if (id === conversationId) void navigate("/conversations");
                }}
              />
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
              onListChange={onListChange}
              onMissing={leaveUnavailable}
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
  onMissing,
}: {
  id: string;
  onListChange: (event?: ConversationListEvent) => void;
  onMissing: () => void;
}) {
  const { view, loadError, disconnected, refreshing, mutation } =
    useConversation(id, onListChange, onMissing);
  const [text, setText] = useState("");
  const [thinking, setThinking] = useState<{ model?: string; level: string }>();
  const pending = mutation.isPending || refreshing || Boolean(view?.runId);
  const generateDisabled =
    pending || disconnected || Boolean(view?.branchDamaged);
  const generating =
    Boolean(view?.runId) ||
    (mutation.isPending &&
      mutation.variables?.kind !== "branch" &&
      mutation.variables?.kind !== "model");
  const currentModel = modelKey(view?.model);
  const thinkingLevel =
    thinking &&
    thinking.model === currentModel &&
    view?.thinkingLevels.includes(thinking.level)
      ? thinking.level
      : "";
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
  const regenerateRunId =
    canContinue &&
    view.messages.filter((message) => !message.thinking).at(-1)?.user
      ? view.lastRunId
      : "";

  if (loadError) return <Alert type="error" title={loadError} />;

  return (
    <Flex vertical gap="middle">
      <ConversationBranches
        branches={view?.branches}
        disabled={pending || disconnected}
        onSwitch={(leafEventId) =>
          mutation.mutate({ kind: "branch", leafEventId })
        }
      />
      {view?.branchDamaged && (
        <Alert
          type="warning"
          title="当前分支的会话日志损坏，只能查看已恢复的历史。"
        />
      )}
      <ConversationMessages
        messages={view?.messages}
        actionsDisabled={generateDisabled}
        onEdit={(itemId, text, onSuccess) =>
          mutation.mutate(
            { kind: "edit", itemId, text, thinkingLevel },
            { onSuccess },
          )
        }
        onRegenerate={(itemId) =>
          mutation.mutate({ kind: "regenerate", itemId, thinkingLevel })
        }
        pendingLabel={
          generating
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
          if (!view || generateDisabled || !text.trim()) return;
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
            disabled={pending || view?.branchDamaged}
          />
          <Flex gap="small" align="center" wrap>
            {submitting && (
              <Typography.Text type="secondary" role="status">
                正在提交提问…
              </Typography.Text>
            )}
            {view && (
              <ConversationModelPicker
                model={view.model}
                modelName={view.modelName}
                disabled={mutation.isPending || refreshing || disconnected}
                onChange={(model) => {
                  setThinking(undefined);
                  mutation.mutate({ kind: "model", model });
                }}
              />
            )}
            {!!view?.thinkingLevels.length && (
              <Select
                aria-label="思考档位"
                value={thinkingLevel}
                disabled={generateDisabled}
                onChange={(level) =>
                  setThinking({ model: currentModel, level })
                }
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
            {regenerateRunId && !generateDisabled && (
              <RegenerateAnswer
                disabled={false}
                label="重新生成本次回答"
                onRegenerate={() =>
                  mutation.mutate({
                    kind: "regenerate",
                    runId: regenerateRunId,
                    thinkingLevel,
                  })
                }
              />
            )}
            {canContinue && !generateDisabled && (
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
                disabled={!view || generateDisabled || !text.trim()}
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
