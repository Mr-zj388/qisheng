import type { SidebarProject } from "@qisheng/proto/conversations/v1/projects_pb";
import { Button, Dropdown, Flex, Typography, theme } from "antd";
import {
  useState,
  type DragEvent,
  type Dispatch,
  type SetStateAction,
} from "react";

export function ProjectGroupHeader({
  project,
  projects,
  busy,
  creatingConversation,
  dragged,
  setDragged,
  onCreate,
  onRename,
  onRemove,
  onMove,
}: {
  project: SidebarProject;
  projects: SidebarProject[];
  busy: boolean;
  creatingConversation: boolean;
  dragged: string;
  setDragged: Dispatch<SetStateAction<string>>;
  onCreate: () => void;
  onRename: () => void;
  onRemove: () => void;
  onMove: (id: string, beforeProjectId: string) => void;
}) {
  const { token } = theme.useToken();
  const [hover, setHover] = useState<"before" | "after">();
  const index = projects.indexOf(project);
  const next = projects[index + 1]?.id ?? "";
  const placement = (event: DragEvent) => {
    const rect = event.currentTarget.getBoundingClientRect();
    return event.clientY < rect.top + rect.height / 2 ? "before" : "after";
  };
  const canDrop = dragged !== "" && dragged !== project.id && !busy;

  return (
    <Flex
      align="center"
      gap={2}
      style={{
        borderTop:
          "2px solid " +
          (canDrop && hover === "before" ? token.colorPrimary : "transparent"),
        borderBottom:
          "2px solid " +
          (canDrop && hover === "after" ? token.colorPrimary : "transparent"),
      }}
      onDragOver={(event) => {
        if (!canDrop) return;
        event.preventDefault();
        event.dataTransfer.dropEffect = "move";
        setHover(placement(event));
      }}
      onDragLeave={(event) => {
        if (
          !(event.relatedTarget instanceof Node) ||
          !event.currentTarget.contains(event.relatedTarget)
        ) {
          setHover(undefined);
        }
      }}
      onDrop={(event) => {
        if (!canDrop) return;
        event.preventDefault();
        const before = placement(event) === "before" ? project.id : next;
        setHover(undefined);
        setDragged("");
        if (dragged !== before) onMove(dragged, before);
      }}
    >
      <Typography.Text
        strong
        ellipsis
        title={project.directory}
        draggable={!busy && projects.length > 1}
        style={{
          flex: 1,
          minWidth: 0,
          cursor: projects.length > 1 && !busy ? "grab" : undefined,
        }}
        onDragStart={(event) => {
          event.dataTransfer.effectAllowed = "move";
          event.dataTransfer.setData("text/plain", project.id);
          setDragged(project.id);
        }}
        onDragEnd={() => setDragged("")}
      >
        {project.name}
      </Typography.Text>
      <Button
        type="text"
        size="small"
        aria-label={`在「${project.name}」中新建会话`}
        title="新建项目会话"
        disabled={creatingConversation}
        onClick={onCreate}
      >
        +
      </Button>
      <Dropdown
        trigger={["click"]}
        menu={{
          items: [
            { key: "rename", label: "改名" },
            { key: "up", label: "上移", disabled: index === 0 },
            { key: "down", label: "下移", disabled: !next },
            { key: "remove", label: "移除", danger: true },
          ],
          onClick: ({ key }) => {
            if (key === "rename") onRename();
            if (key === "remove") onRemove();
            if (key === "up") onMove(project.id, projects[index - 1].id);
            if (key === "down")
              onMove(project.id, projects[index + 2]?.id ?? "");
          },
        }}
      >
        <Button
          type="text"
          size="small"
          disabled={busy}
          aria-label={`管理项目：${project.name}`}
        >
          ⋯
        </Button>
      </Dropdown>
    </Flex>
  );
}
