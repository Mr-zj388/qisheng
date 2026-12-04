import { CodeHighlighter } from "@ant-design/x";
import {
  XMarkdown,
  type ComponentProps,
  type Tokens,
  type XMarkdownProps,
} from "@ant-design/x-markdown";
import { Button, Flex } from "antd";
import { useState } from "react";

const markdownConfig: XMarkdownProps["config"] = {
  gfm: true,
  renderer: {
    html: () => "",
    link(link) {
      // 链接标签内的图片仅保留替代文字，包括加粗等行内标记中的图片。
      const replaceImages = (
        tokens: Tokens.Link["tokens"],
      ): Tokens.Link["tokens"] =>
        tokens.map((token) => {
          if (token.type === "image") {
            return {
              type: "text",
              raw: token.raw,
              text: this.parser.parseInline(
                token.tokens ?? [],
                this.parser.textRenderer,
              ),
            };
          }
          return "tokens" in token && Array.isArray(token.tokens)
            ? { ...token, tokens: replaceImages(token.tokens) }
            : token;
        });
      link.tokens = replaceImages(link.tokens);
      return false;
    },
    image(image) {
      // 在解析阶段改成链接，任何阶段都不生成带 src 的图片节点。
      const { raw, href, title, text = "", tokens } = image;
      const label = text || "查看图片";
      return this.link({
        type: "link",
        raw,
        href,
        title,
        text: label,
        tokens: tokens.length
          ? tokens
          : [{ type: "text", raw: label, text: label }],
      });
    },
  },
};

function AnswerLink({ href, children }: ComponentProps<{ href?: string }>) {
  const url = href && URL.parse(href);
  if (!url || (url.protocol !== "https:" && url.protocol !== "http:")) {
    return <>{children}</>;
  }
  return (
    <a href={url.href} target="_blank" rel="noopener noreferrer">
      {children}
    </a>
  );
}

function AnswerCode({ block, lang, children }: ComponentProps) {
  const [copy, setCopy] = useState<{ code: string; label: string }>();
  if (!block || typeof children !== "string") return <code>{children}</code>;

  const language = lang?.split(/\s+/, 1)[0] || "text";
  const code = children.replace(/\n$/, "");
  return (
    <CodeHighlighter
      lang={language}
      prismLightMode={false}
      // 使用随包提供的语言，避免根据模型输出拼接模块加载地址。
      highlightProps={{ useInlineStyles: false }}
      header={
        <Flex
          className="conversation-messages__code-header"
          align="center"
          justify="space-between"
          gap="small"
        >
          <span>{language}</span>
          <Button
            size="small"
            onClick={() => {
              void navigator.clipboard.writeText(code).then(
                () => setCopy({ code, label: "已复制" }),
                () => setCopy({ code, label: "复制失败，请手动复制" }),
              );
            }}
          >
            {copy?.code === code ? copy.label : "复制代码"}
          </Button>
        </Flex>
      }
    >
      {children}
    </CodeHighlighter>
  );
}

const markdownComponents = {
  a: AnswerLink,
  code: AnswerCode,
  pre: ({ children }: ComponentProps) => (
    <div className="conversation-messages__code">{children}</div>
  ),
};

export function ConversationAnswer({
  text,
  streaming,
  label = "回答内容",
}: {
  text: string;
  streaming: boolean;
  label?: string;
}) {
  return (
    <div aria-label={label}>
      <XMarkdown
        content={text}
        config={markdownConfig}
        components={markdownComponents}
        streaming={{ hasNextChunk: streaming }}
      />
    </div>
  );
}
