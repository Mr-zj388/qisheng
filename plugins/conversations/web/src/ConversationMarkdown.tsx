import { CodeHighlighter } from "@ant-design/x";
import {
  XMarkdown,
  type ComponentProps,
  type Tokens,
  type XMarkdownProps,
} from "@ant-design/x-markdown";
import { Button, Flex } from "antd";
import { useContext, useMemo, useState, type MouseEvent } from "react";
import { ExternalLinkClientContext, openExternalLink } from "@qisheng/ui-sdk";

const htmlEscapes: Record<string, string> = {
  "&": "&amp;",
  "<": "&lt;",
  ">": "&gt;",
  '"': "&quot;",
  "'": "&#39;",
};

function plainText(tokens: Tokens.Link["tokens"]): string {
  return tokens
    .map((token) =>
      "tokens" in token && Array.isArray(token.tokens)
        ? plainText(token.tokens)
        : "text" in token && typeof token.text === "string"
          ? token.text
          : "",
    )
    .join("");
}

function imageLabel(tokens: Tokens.Link["tokens"], fallback = ""): Tokens.Text {
  const text = plainText(tokens) || fallback;
  return { type: "text", raw: text, text };
}

const markdownConfig: XMarkdownProps["config"] = {
  gfm: true,
  renderer: {
    html: () => "",
    text(token) {
      if ("tokens" in token && token.tokens)
        return this.parser.parseInline(token.tokens);
      // 保留 Marked 已生成的内容（例如任务列表），其余文本按标准转义。
      if ("escaped" in token && token.escaped) return token.text;
      return token.text.replace(
        /[<>"']|&(?!(?:#\d{1,7}|#[xX][\da-fA-F]{1,6}|\w+);)/g,
        (char) => htmlEscapes[char],
      );
    },
    link(link) {
      // 链接标签内的图片仅保留替代文字，包括加粗等行内标记中的图片。
      const replaceImages = (
        tokens: Tokens.Link["tokens"],
      ): Tokens.Link["tokens"] =>
        tokens.map((token) => {
          if (token.type === "image") return imageLabel(token.tokens ?? []);
          return "tokens" in token && Array.isArray(token.tokens)
            ? { ...token, tokens: replaceImages(token.tokens) }
            : token;
        });
      link.tokens = replaceImages(link.tokens);
      return false;
    },
    image(image) {
      // 在解析阶段改成链接，任何阶段都不生成带 src 的图片节点。
      const label = imageLabel(image.tokens, "查看图片");
      return this.link({
        ...image,
        type: "link",
        text: label.text,
        tokens: [label],
      });
    },
  },
};

// 只接受 Markdown 渲染器产生的节点和属性。代码块的 data 属性用于围栏元数据。
const markdownHTML: XMarkdownProps["dompurifyConfig"] = {
  ALLOWED_TAGS: [
    "a",
    "blockquote",
    "br",
    "code",
    "del",
    "em",
    "h1",
    "h2",
    "h3",
    "h4",
    "h5",
    "h6",
    "hr",
    "input",
    "li",
    "ol",
    "p",
    "pre",
    "strong",
    "table",
    "tbody",
    "td",
    "th",
    "thead",
    "tr",
    "ul",
  ],
  ALLOWED_ATTR: [
    "align",
    "checked",
    "class",
    "data-block",
    "data-lang",
    "data-state",
    "disabled",
    "href",
    "start",
    "title",
    "type",
  ],
  ALLOW_ARIA_ATTR: false,
  ALLOW_DATA_ATTR: false,
};

function MarkdownLink({ href, children }: ComponentProps<{ href?: string }>) {
  const client = useContext(ExternalLinkClientContext);
  const [error, setError] = useState("");
  const url = href && URL.parse(href);
  if (!url || (url.protocol !== "https:" && url.protocol !== "http:")) {
    return <>{children}</>;
  }
  const open = (event: MouseEvent<HTMLAnchorElement>) => {
    if (event.button !== (event.type === "auxclick" ? 1 : 0)) return;
    event.preventDefault();
    setError("");
    void openExternalLink(url, client).catch((cause: unknown) =>
      setError(cause instanceof Error ? cause.message : "无法打开外部链接"),
    );
  };
  return (
    <>
      <a
        href={url.href}
        target="_blank"
        rel="noopener noreferrer"
        onClick={open}
        onAuxClick={open}
        onContextMenu={
          client === "browser" ? undefined : (event) => event.preventDefault()
        }
      >
        {children}
      </a>
      {error && <span role="alert"> {error}</span>}
    </>
  );
}

function MarkdownCode({ block, lang, children }: ComponentProps) {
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
  a: MarkdownLink,
  code: MarkdownCode,
  pre: ({ children }: ComponentProps) => (
    <div className="conversation-messages__code">{children}</div>
  ),
};

export function ConversationMarkdown({
  text,
  streaming,
  label,
}: {
  text: string;
  streaming: boolean;
  label: "回答内容" | "思考内容" | "压缩摘要";
}) {
  const streamingOptions = useMemo(
    () => ({ hasNextChunk: streaming, incremental: true }),
    [streaming],
  );
  return (
    <div aria-label={label}>
      <XMarkdown
        content={text}
        config={markdownConfig}
        components={markdownComponents}
        dompurifyConfig={markdownHTML}
        streaming={streamingOptions}
      />
    </div>
  );
}
