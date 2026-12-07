import { Bubble } from "@ant-design/x";
import { Button, ConfigProvider, Flex, Tag, Typography } from "antd";
import {
  IncompleteReason,
  ItemStatus,
} from "@qisheng/proto/common/v1/conversation_item_pb";
import {
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { EditQuestion, RegenerateAnswer } from "./ConversationBranches";
import { ConversationMarkdown } from "./ConversationMarkdown";
import { ConversationThinking } from "./ConversationThinking";
import type { Message } from "./useConversation";
import markdownStyles from "@ant-design/x-markdown/es/XMarkdown/index.css?inline";
import styles from "./conversation-messages.css?inline";

const BOTTOM_TOLERANCE_PX = 2;

export function ConversationMessages({
  messages,
  pendingLabel,
  runNotice,
  hasActiveRun,
  actionsDisabled,
  onEdit,
  onRegenerate,
}: {
  messages?: Message[];
  pendingLabel?: string;
  runNotice?: string;
  hasActiveRun: boolean;
  actionsDisabled: boolean;
  onEdit: (itemId: string, text: string, onSuccess: () => void) => void;
  onRegenerate: (itemId: string) => void;
}) {
  const { csp } = useContext(ConfigProvider.ConfigContext);
  const scroll = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const previousBottom = useRef(0);
  const previous = useRef(messages);
  const [hasNewContent, setHasNewContent] = useState(false);

  const followLatest = useCallback((viewport: HTMLDivElement) => {
    const bottom = viewport.scrollHeight - viewport.clientHeight;
    // scroll 通知可能晚于渲染，直接用当前位置与上次布局的底部比较。
    const wasAtBottom =
      viewport.scrollTop >=
      Math.min(previousBottom.current, bottom) - BOTTOM_TOLERANCE_PX;
    previousBottom.current = bottom;
    if (wasAtBottom) viewport.scrollTop = bottom;
    return wasAtBottom;
  }, []);

  useLayoutEffect(() => {
    const viewport = scroll.current;
    const list = content.current;
    if (!viewport || !list) return;

    // 高亮加载、窗口缩放等也可能改变高度。
    const observer = new ResizeObserver(() => followLatest(viewport));
    observer.observe(viewport);
    observer.observe(list);
    return () => observer.disconnect();
  }, [followLatest]);

  useLayoutEffect(() => {
    const viewport = scroll.current;
    if (
      viewport &&
      !followLatest(viewport) &&
      messages?.some((message, index) => {
        const old = previous.current?.[index];
        return message.id !== old?.id || message.text !== old.text;
      })
    ) {
      setHasNewContent(true);
    }
    previous.current = messages;
  }, [followLatest, messages, pendingLabel, runNotice, hasActiveRun]);

  return (
    <div className="conversation-messages">
      <style nonce={csp?.nonce}>{markdownStyles + styles}</style>
      <div
        className="conversation-messages__viewport"
        role="log"
        aria-label="会话内容"
        aria-live="off"
        tabIndex={0}
        ref={scroll}
        onScroll={(event) => {
          const { scrollHeight, clientHeight, scrollTop } = event.currentTarget;
          if (scrollHeight - clientHeight - scrollTop <= BOTTOM_TOLERANCE_PX)
            setHasNewContent(false);
        }}
      >
        <Flex ref={content} vertical gap="middle">
          {messages?.map((message) => {
            const incomplete =
              message.status !== ItemStatus.INCOMPLETE
                ? undefined
                : message.incompleteReason ===
                    IncompleteReason.PROCESS_INTERRUPTED
                  ? "未完成 · 已中断"
                  : "未完成";
            if (message.thinking) {
              return (
                <ConversationThinking
                  key={message.id}
                  text={message.text}
                  streaming={hasActiveRun && !!message.streaming}
                  incomplete={incomplete ?? ""}
                />
              );
            }
            return message.continued ? (
              <Typography.Text key={message.id} type="secondary">
                继续
              </Typography.Text>
            ) : (
              <Bubble
                key={message.id}
                role={message.user ? undefined : "group"}
                aria-label={message.user ? undefined : "回答"}
                placement={message.user ? "end" : "start"}
                header={
                  message.user ? "提问" : message.modelLabel || "通用助手"
                }
                variant={message.user ? "filled" : "outlined"}
                style={{
                  alignSelf: message.user ? "flex-end" : "stretch",
                  maxWidth: "100%",
                }}
                styles={{
                  body: { minWidth: 0, flex: message.user ? undefined : 1 },
                }}
                footer={
                  message.user ? (
                    <EditQuestion
                      text={message.text}
                      disabled={actionsDisabled}
                      onEdit={(text, onSuccess) =>
                        onEdit(message.id, text, onSuccess)
                      }
                    />
                  ) : (
                    !message.pending && (
                      <Flex align="center" gap="small" wrap>
                        {incomplete && <Tag color="warning">{incomplete}</Tag>}
                        <RegenerateAnswer
                          disabled={actionsDisabled}
                          onRegenerate={() => onRegenerate(message.id)}
                        />
                      </Flex>
                    )
                  )
                }
                content={
                  message.user ? (
                    <div
                      aria-label="提问内容"
                      className="conversation-messages__question"
                    >
                      {message.text}
                    </div>
                  ) : (
                    <ConversationMarkdown
                      label="回答内容"
                      text={message.text}
                      streaming={hasActiveRun && !!message.pending}
                    />
                  )
                }
              />
            );
          })}
          {pendingLabel && (
            <Bubble
              variant="borderless"
              content={
                <Typography.Text type="secondary" role="status">
                  {pendingLabel}
                </Typography.Text>
              }
            />
          )}
          {!messages && (
            <Typography.Text role="status">正在读取会话…</Typography.Text>
          )}
          {runNotice && (
            <Typography.Text type="secondary" role="status">
              {runNotice}
            </Typography.Text>
          )}
        </Flex>
      </div>
      {hasNewContent && (
        <div className="conversation-messages__new-content">
          <Button
            shape="round"
            onClick={() => {
              const viewport = scroll.current;
              if (!viewport) return;
              previousBottom.current =
                viewport.scrollHeight - viewport.clientHeight;
              viewport.scrollTop = previousBottom.current;
              viewport.focus({ preventScroll: true });
              setHasNewContent(false);
            }}
          >
            查看新内容
          </Button>
        </div>
      )}
    </div>
  );
}
