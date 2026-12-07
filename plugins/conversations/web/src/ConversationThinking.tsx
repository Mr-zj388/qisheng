import { Tag, theme } from "antd";
import { useState } from "react";
import { ConversationMarkdown } from "./ConversationMarkdown";

interface ConversationThinkingProps {
  text: string;
  streaming: boolean;
  incomplete: string;
}

export function ConversationThinking({
  text,
  streaming,
  incomplete,
}: ConversationThinkingProps) {
  const { token } = theme.useToken();
  const [toggle, setToggle] = useState({
    streaming,
    open: streaming,
  });
  const open = toggle.streaming === streaming ? toggle.open : streaming;

  return (
    <details
      open={open}
      onToggle={(event) => {
        const next = event.currentTarget.open;
        if (next !== open) setToggle({ streaming, open: next });
      }}
      style={{
        color: token.colorTextSecondary,
        borderInlineStart: `2px solid ${token.colorBorderSecondary}`,
        paddingInlineStart: token.paddingSM,
      }}
    >
      <summary style={{ cursor: "pointer" }}>
        {streaming ? "正在思考" : "思考过程"}
        {incomplete && (
          <Tag color="warning" style={{ marginInlineStart: token.marginXS }}>
            {incomplete}
          </Tag>
        )}
      </summary>
      <ConversationMarkdown
        text={text}
        streaming={streaming}
        label="思考内容"
      />
    </details>
  );
}
