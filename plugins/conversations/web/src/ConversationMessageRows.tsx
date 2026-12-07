import { Bubble } from "@ant-design/x";
import { ConfigProvider, Flex, Tag, Typography } from "antd";
import {
  IncompleteReason,
  ItemStatus,
} from "@qisheng/proto/common/v1/conversation_item_pb";
import { useContext } from "react";
import { EditQuestion, RegenerateAnswer } from "./ConversationBranches";
import { ConversationCompaction } from "./ConversationCompaction";
import { ConversationMarkdown } from "./ConversationMarkdown";
import { ConversationThinking } from "./ConversationThinking";
import type { Message } from "./useConversation";
import markdownStyles from "@ant-design/x-markdown/es/XMarkdown/index.css?inline";

export interface ConversationMessageActions {
  actionsDisabled: boolean;
  onEdit: (itemId: string, text: string, onSuccess: () => void) => void;
  onRegenerate: (itemId: string) => void;
}

export default function ConversationMessageRows({
  messages,
  hasActiveRun,
  actionsDisabled,
  onEdit,
  onRegenerate,
}: ConversationMessageActions & {
  messages: Message[];
  hasActiveRun: boolean;
}) {
  const { csp } = useContext(ConfigProvider.ConfigContext);
  return (
    <>
      <style nonce={csp?.nonce}>{markdownStyles}</style>
      {messages.map((message) => {
        if (message.compaction) {
          return (
            <ConversationCompaction key={message.id} text={message.text} />
          );
        }
        const incomplete =
          message.status !== ItemStatus.INCOMPLETE
            ? undefined
            : message.incompleteReason === IncompleteReason.PROCESS_INTERRUPTED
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
            header={message.user ? "提问" : message.modelLabel || "通用助手"}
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
    </>
  );
}
