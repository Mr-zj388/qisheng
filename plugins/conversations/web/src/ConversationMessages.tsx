import { Button, ConfigProvider, Flex, Typography } from "antd";
import {
  lazy,
  Suspense,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import type { ConversationMessageActions } from "./ConversationMessageRows";
import type { Message } from "./useConversation";
import styles from "./conversation-messages.css?inline";

// 消息渲染器按需下载。视口和提交占位可独立显示。
const ConversationMessageRows = lazy(() => import("./ConversationMessageRows"));

const BOTTOM_TOLERANCE_PX = 2;

export function ConversationMessages({
  messages,
  loadingLabel = "正在读取会话…",
  pendingLabel,
  runNotice,
  hasActiveRun,
  actionsDisabled,
  onEdit,
  onRegenerate,
}: {
  messages?: Message[];
  loadingLabel?: string;
  pendingLabel?: string;
  runNotice?: string;
  hasActiveRun: boolean;
} & ConversationMessageActions) {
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
      <style nonce={csp?.nonce}>{styles}</style>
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
          {messages?.length ? (
            <Suspense
              fallback={
                <Typography.Text type="secondary" role="status">
                  正在加载消息…
                </Typography.Text>
              }
            >
              <ConversationMessageRows
                messages={messages}
                hasActiveRun={hasActiveRun}
                actionsDisabled={actionsDisabled}
                onEdit={onEdit}
                onRegenerate={onRegenerate}
              />
            </Suspense>
          ) : null}
          {pendingLabel && (
            <Typography.Text type="secondary" role="status">
              {pendingLabel}
            </Typography.Text>
          )}
          {!messages && (
            <Typography.Text role="status">{loadingLabel}</Typography.Text>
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
