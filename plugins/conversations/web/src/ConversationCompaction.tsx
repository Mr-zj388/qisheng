import { theme } from "antd";
import { ConversationMarkdown } from "./ConversationMarkdown";

export function ConversationCompaction({ text }: { text: string }) {
  const { token } = theme.useToken();
  return (
    <details
      style={{
        color: token.colorTextSecondary,
        borderBlockStart: `1px solid ${token.colorBorderSecondary}`,
        paddingBlockStart: token.paddingXS,
      }}
    >
      <summary style={{ cursor: "pointer" }}>已压缩上下文</summary>
      <ConversationMarkdown text={text} streaming={false} label="压缩摘要" />
    </details>
  );
}
