import {
  ConversationType,
  type Conversation,
} from "@qisheng/proto/conversations/v1/conversations_pb";
import { useMutation } from "@tanstack/react-query";
import {
  Alert,
  Button,
  Dropdown,
  Flex,
  Input,
  Modal,
  Typography,
  theme,
} from "antd";
import { useState, type ReactNode } from "react";
import { Link } from "react-router";
import * as api from "./conversations.api";

interface SidebarItem {
  id: string;
  title: string;
}

interface SidebarGroup {
  id: string;
  label: string;
  heading: ReactNode;
  items: Conversation[];
}

export function ConversationSidebarItems({
  groups,
  selectedId,
  onChange,
  onDelete,
}: {
  groups: SidebarGroup[];
  selectedId: string | undefined;
  onChange: () => void;
  onDelete: (id: string) => void;
}) {
  const { token } = theme.useToken();
  const [editing, setEditing] = useState<SidebarItem>();
  const [title, setTitle] = useState("");
  const [deleted, setDeleted] = useState<SidebarItem[]>([]);
  const rename = useMutation({
    mutationFn: ({ id, title }: SidebarItem) =>
      api.renameConversation(id, { title }),
    onSuccess: () => {
      setEditing(undefined);
      onChange();
    },
  });
  const archive = useMutation({
    mutationFn: ({ item, restore }: { item: SidebarItem; restore: boolean }) =>
      restore
        ? api.restoreConversation(item.id)
        : api.deleteConversation(item.id),
    onSuccess: (_, { item, restore }) => {
      setDeleted((entries) =>
        restore
          ? entries.filter((entry) => entry.id !== item.id)
          : [...entries, item],
      );
      if (!restore) onDelete(item.id);
      onChange();
    },
  });
  const normalized = title.trim();
  const validTitle = normalized !== "" && Array.from(normalized).length <= 30;
  const submitRename = () => {
    if (editing && validTitle && !rename.isPending) {
      rename.mutate({ id: editing.id, title: normalized });
    }
  };

  return (
    <>
      {archive.error && <Alert type="error" title={archive.error.message} />}
      {deleted.map((item) => (
        <Alert
          key={item.id}
          type="info"
          title={`已删除「${item.title}」`}
          action={
            <Button
              size="small"
              autoInsertSpace={false}
              disabled={archive.isPending}
              onClick={() => archive.mutate({ item, restore: true })}
            >
              撤销
            </Button>
          }
          closable={{
            afterClose: () =>
              setDeleted((entries) =>
                entries.filter((entry) => entry.id !== item.id),
              ),
          }}
        />
      ))}
      {groups.map((group) => (
        <section key={group.id} aria-label={group.label}>
          <Flex vertical gap="small">
            {group.heading}
            {group.items.map((conversation) => {
              const id = conversation.metadata?.id;
              if (!id) return null;
              const defaultTitle =
                conversation.metadata?.type === ConversationType.PROJECT
                  ? "项目会话"
                  : "日常会话";
              const item = { id, title: conversation.title || defaultTitle };
              const selected = id === selectedId;
              return (
                <Flex
                  key={id}
                  align="center"
                  style={{
                    background: selected ? token.colorPrimaryBg : undefined,
                    borderRadius: token.borderRadius,
                    padding: token.paddingXS,
                  }}
                >
                  <Link
                    to={"/conversations/" + id}
                    aria-current={selected ? "page" : undefined}
                    style={{
                      flex: 1,
                      minWidth: 0,
                      overflowWrap: "anywhere",
                      color: selected
                        ? token.colorPrimaryText
                        : token.colorText,
                    }}
                  >
                    {item.title}
                    <br />
                    <Typography.Text type="secondary">
                      {new Date(conversation.updatedAt).toLocaleString()}
                    </Typography.Text>
                  </Link>
                  <Dropdown
                    trigger={["click"]}
                    menu={{
                      items: [
                        { key: "rename", label: "改名" },
                        {
                          key: "export",
                          label: (
                            <a href={api.conversationExportURL(id)} download>
                              导出 JSONL
                            </a>
                          ),
                        },
                        {
                          key: "delete",
                          label: "删除",
                          danger: true,
                          disabled: archive.isPending,
                        },
                      ],
                      onClick: ({ key }) => {
                        if (key === "rename") {
                          rename.reset();
                          setTitle(conversation.title);
                          setEditing(item);
                        }
                        if (key === "delete")
                          archive.mutate({ item, restore: false });
                      },
                    }}
                  >
                    <Button
                      type="text"
                      size="small"
                      aria-label={`管理会话：${item.title}`}
                    >
                      ⋯
                    </Button>
                  </Dropdown>
                </Flex>
              );
            })}
          </Flex>
        </section>
      ))}
      <Modal
        title="会话改名"
        open={editing !== undefined}
        okText="保存"
        cancelText="取消"
        confirmLoading={rename.isPending}
        okButtonProps={{ disabled: !validTitle, autoInsertSpace: false }}
        cancelButtonProps={{ autoInsertSpace: false }}
        onOk={submitRename}
        onCancel={() => {
          if (!rename.isPending) setEditing(undefined);
        }}
      >
        <Input
          aria-label="会话标题"
          value={title}
          onChange={(event) => setTitle(event.target.value)}
          onPressEnter={submitRename}
        />
        {!validTitle && title.trim() !== "" && (
          <Typography.Text type="danger">会话标题最多 30 个字</Typography.Text>
        )}
        {rename.error && <Alert type="error" title={rename.error.message} />}
      </Modal>
    </>
  );
}
