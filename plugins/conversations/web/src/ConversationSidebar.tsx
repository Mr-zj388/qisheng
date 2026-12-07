import type {
  Conversation,
  ConversationListEvent,
} from "@qisheng/proto/conversations/v1/conversations_pb";
import type { SidebarProject } from "@qisheng/proto/conversations/v1/projects_pb";
import {
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { Alert, Button, Card, Flex, Input, Modal, Typography } from "antd";
import { useEffect, useState } from "react";
import { useNavigate } from "react-router";
import { ConversationSidebarItems } from "./ConversationSidebarItems";
import { ProjectGroupHeader } from "./ProjectGroupHeader";
import {
  conversationReadRetries,
  isServiceUnavailable,
} from "./conversation-startup";
import * as conversations from "./conversations.api";
import * as api from "./projects.api";
import { conversationListKey } from "./useConversation";

type ProjectDialog =
  { kind: "create" } | { kind: "rename" | "remove"; project: SidebarProject };

type ProjectAction =
  | { kind: "create"; directory: string }
  | { kind: "rename"; id: string; name: string }
  | { kind: "remove"; id: string }
  | { kind: "move"; id: string; before: string };

export function ConversationSidebar({
  selectedId,
  onChange,
  onListChange,
  onDelete,
}: {
  selectedId: string | undefined;
  onChange: () => void;
  onListChange: (event?: ConversationListEvent) => void;
  onDelete: (id: string) => void;
}) {
  const client = useQueryClient();
  const navigate = useNavigate();
  const [dialog, setDialog] = useState<ProjectDialog>();
  const [value, setValue] = useState("");
  const [dragged, setDragged] = useState("");
  const list = useInfiniteQuery({
    queryKey: conversationListKey,
    initialPageParam: "",
    queryFn: ({ pageParam, signal }) =>
      conversations.listConversations(pageParam, signal),
    getNextPageParam: (last) => last.nextCursor || undefined,
    ...conversationReadRetries,
  });
  const hasList = list.data !== undefined;
  useEffect(() => {
    if (!selectedId && hasList)
      return conversations.subscribeConversationList(onListChange);
  }, [hasList, onListChange, selectedId]);
  const projectsQuery = useQuery({
    queryKey: api.projectListKey,
    queryFn: ({ signal }) => api.listProjects(signal),
    ...conversationReadRetries,
  });
  const create = useMutation({
    mutationFn: conversations.createConversation,
    onSuccess: (result) => {
      const id = result.conversation?.metadata?.id;
      if (id) void navigate("/conversations/" + id);
      onChange();
    },
  });
  const changeProject = useMutation({
    mutationFn: async (action: ProjectAction) => {
      switch (action.kind) {
        case "create":
          await api.createProject({ directory: action.directory });
          break;
        case "rename":
          await api.renameProject(action.id, { name: action.name });
          break;
        case "remove":
          await api.removeProject(action.id);
          break;
        case "move":
          await api.moveProject(action.id, { beforeProjectId: action.before });
          break;
      }
    },
    onSuccess: (_, action) => {
      if (action.kind !== "move") setDialog(undefined);
      return client.invalidateQueries({ queryKey: api.projectListKey });
    },
  });
  const picker = useMutation({
    mutationFn: api.pickDirectory,
    onSuccess: ({ directory }) => {
      if (directory) setValue(directory);
    },
  });
  const openDialog = (next: ProjectDialog) => {
    setValue(next.kind === "rename" ? next.project.name : "");
    changeProject.reset();
    picker.reset();
    setDialog(next);
  };
  const dialogBusy = changeProject.isPending || picker.isPending;
  const submit = () => {
    if (!dialog || dialogBusy) return;
    if (dialog.kind === "remove") {
      changeProject.mutate({ kind: "remove", id: dialog.project.id });
    } else if (value.trim() !== "") {
      changeProject.mutate(
        dialog.kind === "create"
          ? { kind: "create", directory: value }
          : { kind: "rename", id: dialog.project.id, name: value },
      );
    }
  };

  const projects = projectsQuery.data?.projects ?? [];
  const byProject = new Map(
    projects.map(({ id }) => [id, new Array<Conversation>()]),
  );
  const ungrouped: Conversation[] = [];
  for (const page of list.data?.pages ?? []) {
    for (const item of page.items) {
      const projectId = item.metadata?.projectId ?? "";
      if (projectId && !projectsQuery.data) continue;
      (byProject.get(projectId) ?? ungrouped).push(item);
    }
  }
  const createDisabled = !hasList || create.isPending;
  const sidebarError =
    create.error ??
    list.error ??
    (changeProject.variables?.kind === "move" ? changeProject.error : null);
  const dialogError = picker.error ?? changeProject.error;

  return (
    <Card size="small" style={{ width: "min(100%, 14rem)" }}>
      <Flex vertical gap="small">
        <Button
          type="primary"
          loading={create.isPending && !create.variables}
          disabled={createDisabled}
          onClick={() => create.mutate("")}
        >
          新建会话
        </Button>
        <Button
          disabled={changeProject.isPending}
          onClick={() => openDialog({ kind: "create" })}
        >
          新建项目
        </Button>
        {sidebarError && <Alert type="error" title={sidebarError.message} />}
        {list.isError && (
          <Button loading={list.isFetching} onClick={() => void list.refetch()}>
            重试读取会话列表
          </Button>
        )}
        {projectsQuery.isFetching &&
          isServiceUnavailable(projectsQuery.failureReason) && (
            <Typography.Text type="secondary" role="status">
              正在等待项目服务启动…
            </Typography.Text>
          )}
        {projectsQuery.isError && (
          <Alert
            type="warning"
            title={projectsQuery.data ? "项目分组更新失败" : "项目分组暂不可用"}
            action={
              <Button
                size="small"
                loading={projectsQuery.isFetching}
                onClick={() => void projectsQuery.refetch()}
              >
                重试项目分组
              </Button>
            }
          />
        )}
        <Flex vertical gap="small" role="navigation" aria-label="会话列表">
          {list.isPending && (
            <Typography.Text type="secondary" role="status">
              {isServiceUnavailable(list.failureReason)
                ? "正在等待会话服务启动…"
                : "正在读取会话列表…"}
            </Typography.Text>
          )}
          <ConversationSidebarItems
            groups={[
              ...projects.map((project) => ({
                id: project.id,
                label: project.name,
                items: byProject.get(project.id) ?? [],
                heading: (
                  <ProjectGroupHeader
                    project={project}
                    projects={projects}
                    busy={changeProject.isPending}
                    creatingConversation={createDisabled}
                    dragged={dragged}
                    setDragged={setDragged}
                    onCreate={() => create.mutate(project.id)}
                    onRename={() => openDialog({ kind: "rename", project })}
                    onRemove={() => openDialog({ kind: "remove", project })}
                    onMove={(id, before) =>
                      changeProject.mutate({ kind: "move", id, before })
                    }
                  />
                ),
              })),
              {
                id: "",
                label: "未分组",
                heading: <Typography.Text strong>未分组</Typography.Text>,
                items: ungrouped,
              },
            ]}
            selectedId={selectedId}
            onChange={onChange}
            onDelete={onDelete}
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
      <Modal
        title={
          dialog?.kind === "remove"
            ? "移除项目"
            : dialog?.kind === "rename"
              ? "项目改名"
              : "新建项目"
        }
        open={dialog !== undefined}
        onOk={submit}
        onCancel={() => {
          if (!dialogBusy) setDialog(undefined);
        }}
        okText={
          dialog?.kind === "remove"
            ? "移除项目"
            : dialog?.kind === "rename"
              ? "保存"
              : "创建项目"
        }
        cancelText="取消"
        confirmLoading={changeProject.isPending}
        okButtonProps={{
          danger: dialog?.kind === "remove",
          disabled:
            picker.isPending ||
            (dialog?.kind !== "remove" && value.trim() === ""),
          autoInsertSpace: false,
        }}
        cancelButtonProps={{ disabled: dialogBusy, autoInsertSpace: false }}
      >
        <Flex vertical gap="small">
          {dialog?.kind === "remove" ? (
            <Typography.Paragraph>
              移除「{dialog.project.name}
              」后，其中的会话将回到“未分组”。此操作不会删除目录和会话。
            </Typography.Paragraph>
          ) : (
            <Flex gap="small">
              <Input
                aria-label={dialog?.kind === "rename" ? "项目名称" : "项目目录"}
                placeholder={
                  dialog?.kind === "rename" ? undefined : "输入文件夹的绝对路径"
                }
                value={value}
                disabled={dialogBusy}
                onChange={(event) => setValue(event.target.value)}
                onPressEnter={submit}
              />
              {dialog?.kind === "create" &&
                projectsQuery.data?.canPickDirectory && (
                  <Button
                    disabled={changeProject.isPending}
                    loading={picker.isPending}
                    onClick={() => picker.mutate()}
                  >
                    选择文件夹
                  </Button>
                )}
            </Flex>
          )}
          {dialogError && <Alert type="error" title={dialogError.message} />}
        </Flex>
      </Modal>
    </Card>
  );
}
