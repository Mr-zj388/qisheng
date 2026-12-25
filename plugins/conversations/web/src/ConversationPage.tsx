import {
  Alert,
  Button,
  Card,
  Flex,
  Input,
  Select,
  Tag,
  Typography,
} from "antd";
import { ItemStatus } from "@qisheng/proto/common/v1/conversation_item_pb";
import { RunStatus } from "@qisheng/proto/common/v1/run_event_pb";
import {
  ConversationListEventType,
  type ConversationListEvent,
} from "@qisheng/proto/conversations/v1/conversations_pb";
import { useQueryClient } from "@tanstack/react-query";
import { useCallback, useState } from "react";
import { useLocation, useNavigate, useParams } from "react-router";
import { ConversationBranches, RegenerateAnswer } from "./ConversationBranches";
import { ConversationMessages } from "./ConversationMessages";
import { ConversationModelPicker, modelKey } from "./ConversationModelPicker";
import { ConversationSidebar } from "./ConversationSidebar";
import { projectListKey } from "./projects.api";
import {
  conversationListKey,
  getRunControl,
  useConversation,
} from "./useConversation";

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
      if (!event || event.type === ConversationListEventType.PROJECTS_CHANGED) {
        void client
          .cancelQueries({ queryKey: projectListKey })
          .then(() => client.invalidateQueries({ queryKey: projectListKey }));
        if (event) return;
      }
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
    [client, conversationId, leaveUnavailable, refreshList],
  );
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
        <ConversationSidebar
          selectedId={conversationId}
          onChange={refreshList}
          onListChange={onListChange}
          onDelete={(id) => {
            if (id === conversationId) void navigate("/conversations");
          }}
        />
        <div style={{ flex: "1 1 20rem", minWidth: 0 }}>
          {conversationId ? (
            <ConversationPanel
              key={conversationId}
              id={conversationId}
              onListChange={onListChange}
              onMissing={leaveUnavailable}
            />
          ) : (
            <Card>
              <Flex vertical gap="small">
                新建会话或从侧栏打开已有会话。
                <Input.TextArea
                  aria-label="提问"
                  placeholder="输入你的问题"
                  rows={3}
                  disabled
                />
              </Flex>
            </Card>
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
  const {
    view,
    loadError,
    starting,
    disconnected,
    refreshing,
    mutation,
    retryLoad,
  } = useConversation(id, onListChange, onMissing);
  const [text, setText] = useState("");
  const [thinking, setThinking] = useState<{ model?: string; level: string }>();
  const pending =
    !view || mutation.isPending || refreshing || Boolean(view.runId);
  const generateDisabled =
    pending || disconnected || Boolean(view?.branchDamaged);
  const compacting =
    view?.compacting ||
    (mutation.isPending && mutation.variables?.kind === "compact");
  const generating =
    !compacting &&
    (Boolean(view?.runId) ||
      (mutation.isPending &&
        mutation.variables?.kind !== "branch" &&
        mutation.variables?.kind !== "model"));
  const currentModel = modelKey(view?.model);
  const thinkingLevel =
    thinking &&
    thinking.model === currentModel &&
    view?.thinkingLevels.includes(thinking.level)
      ? thinking.level
      : "";
  const runControl = getRunControl(view);
  const needsRecovery = runControl?.kind === "needs_recovery";
  const controlBusy = mutation.isPending || refreshing || disconnected;
  const stopping = mutation.isPending && mutation.variables?.kind === "stop";
  const submitting = mutation.isPending && mutation.variables?.kind === "ask";
  const canContinue =
    view?.lastRunStatus === RunStatus.STOPPED ||
    view?.lastRunStatus === RunStatus.INTERRUPTED;
  const recentMessages = canContinue
    ? view.messages.filter((message) => !message.compaction)
    : [];
  const runNotice =
    canContinue &&
    (view.lastRunStatus === RunStatus.STOPPED ||
      recentMessages.at(-1)?.status !== ItemStatus.INCOMPLETE)
      ? view.lastRunStatus === RunStatus.INTERRUPTED
        ? "已中断"
        : "已停止"
      : undefined;
  const regenerateRunId =
    canContinue &&
    recentMessages.filter((message) => !message.thinking).at(-1)?.user
      ? view.lastRunId
      : "";
  const problem =
    loadError ||
    mutation.error?.message ||
    view?.compactionError ||
    view?.error;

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
        messages={loadError && !view ? [] : view?.messages}
        loadingLabel={starting ? "正在等待会话服务启动…" : undefined}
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
          compacting
            ? "正在压缩上下文…"
            : runControl?.kind === "waiting_approval"
              ? "等待工具审批…"
              : runControl?.kind === "waiting_continuation"
                ? "已达到步数上限，等待追加步数…"
                : generating
                  ? view?.retry
                    ? `重新连接 ${view.retry.attempt}/${view.retry.maxAttempts}`
                    : "正在生成回答…"
                  : undefined
        }
        runNotice={runNotice}
        hasActiveRun={Boolean(view?.runId)}
      />
      {runControl?.kind === "waiting_approval" && (
        <Alert
          type="warning"
          title={`当前运行等待工具审批（${runControl.approvals.length} 项）`}
          description={
            <Flex vertical gap="small">
              {runControl.approvals.map((item) => (
                <Flex key={item.approvalId} vertical gap={4}>
                  <Flex align="center" gap="small" wrap>
                    <Typography.Text code>{item.toolName}</Typography.Text>
                    <Tag color={item.riskTone}>{item.riskLabel}</Tag>
                    {item.destinationOrigin && (
                      <Typography.Text type="secondary">
                        目标源站：{item.destinationOrigin}
                      </Typography.Text>
                    )}
                  </Flex>
                  {item.argumentsPreview && (
                    <Typography.Text type="secondary" code>
                      {item.argumentsPreview}
                    </Typography.Text>
                  )}
                </Flex>
              ))}
            </Flex>
          }
          action={
            <Flex gap="small" wrap>
              <Button
                size="small"
                type="primary"
                autoInsertSpace={false}
                disabled={controlBusy}
                onClick={() =>
                  mutation.mutate({
                    kind: "decideApprovals",
                    runId: runControl.runId,
                    approved: true,
                    approvalIds: runControl.approvalIds,
                  })
                }
              >
                全部批准
              </Button>
              <Button
                size="small"
                autoInsertSpace={false}
                disabled={controlBusy}
                onClick={() =>
                  mutation.mutate({
                    kind: "decideApprovals",
                    runId: runControl.runId,
                    approved: false,
                    approvalIds: runControl.approvalIds,
                  })
                }
              >
                全部拒绝
              </Button>
            </Flex>
          }
        />
      )}
      {runControl?.kind === "waiting_continuation" && (
        <Alert
          type="info"
          title="当前运行已达到步数上限，可追加步数继续或停止。"
          action={
            <Button
              size="small"
              type="primary"
              autoInsertSpace={false}
              disabled={controlBusy}
              onClick={() =>
                mutation.mutate({ kind: "extend", runId: runControl.runId })
              }
            >
              追加步数
            </Button>
          }
        />
      )}
      {runControl?.kind === "needs_recovery" && (
        <Alert
          type="warning"
          title={
            runControl.unknownCalls.length > 0
              ? `上次运行已中断，有 ${runControl.unknownCalls.length} 项工具调用结果未知，请选择恢复方式。`
              : "上次运行有未完成的工具调用，请先恢复原运行。"
          }
          action={
            <Flex gap="small" wrap>
              {runControl.unknownCalls.length > 0 ? (
                <>
                  <Button
                    size="small"
                    type="primary"
                    autoInsertSpace={false}
                    disabled={controlBusy}
                    onClick={() =>
                      mutation.mutate({
                        kind: "resume",
                        runId: runControl.runId,
                        action: "RECOVERY_ACTION_SKIP",
                        unknownCalls: runControl.unknownCalls,
                      })
                    }
                  >
                    跳过未完成工具并恢复
                  </Button>
                  <Button
                    size="small"
                    autoInsertSpace={false}
                    disabled={controlBusy}
                    onClick={() =>
                      mutation.mutate({
                        kind: "resume",
                        runId: runControl.runId,
                        action: "RECOVERY_ACTION_RETRY",
                        unknownCalls: runControl.unknownCalls,
                      })
                    }
                  >
                    重新执行并恢复
                  </Button>
                </>
              ) : (
                <Button
                  size="small"
                  type="primary"
                  autoInsertSpace={false}
                  disabled={controlBusy}
                  onClick={() =>
                    mutation.mutate({
                      kind: "resume",
                      runId: runControl.runId,
                      unknownCalls: [],
                    })
                  }
                >
                  恢复未完成运行
                </Button>
              )}
            </Flex>
          }
        />
      )}
      {(problem || disconnected) && (
        <Alert
          role="alert"
          type="error"
          title={problem || "会话实时连接已断开，正在重新连接。"}
        />
      )}
      {loadError && <Button onClick={retryLoad}>重试读取会话</Button>}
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
            <Button
              autoInsertSpace={false}
              disabled={generateDisabled || !view?.messages.length}
              onClick={() => mutation.mutate({ kind: "compact" })}
            >
              压缩
            </Button>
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
            {canContinue && !needsRecovery && !generateDisabled && (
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
