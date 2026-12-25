import { toJson } from "@bufbuild/protobuf";
import {
  ConnectionState,
  ServerConfigSchema,
  ToolPreviewSchema,
  type Server,
} from "@qisheng/proto/mcp/v1/mcp_pb";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Alert,
  Button,
  Card,
  Flex,
  Popconfirm,
  Spin,
  Tag,
  Typography,
} from "antd";
import { useState } from "react";
import { ServerEditor } from "./ServerEditor";
import * as api from "./mcp.api";

const key = ["mcp", "servers"];
const labels = {
  [ConnectionState.UNSPECIFIED]: "状态未知",
  [ConnectionState.CONNECTING]: "连接中",
  [ConnectionState.CONNECTED]: "已连接",
  [ConnectionState.DISABLED]: "已停用",
  [ConnectionState.FAILED]: "连接失败",
};
const risks = {
  TOOL_RISK_LEVEL_READ_ONLY: "只读",
  TOOL_RISK_LEVEL_WRITE: "会改动数据",
  TOOL_RISK_LEVEL_DANGEROUS: "危险",
  TOOL_RISK_LEVEL_UNSPECIFIED: "未分级",
};

export function McpSettings() {
  const client = useQueryClient();
  const [editor, setEditor] = useState<{ server?: Server }>();
  const servers = useQuery({
    queryKey: key,
    queryFn: ({ signal }) => api.listServers(signal),
    refetchInterval: 2000,
  });
  const refresh = () => client.invalidateQueries({ queryKey: key });
  const change = useMutation({
    mutationFn: ({
      action,
      server,
    }: {
      action: "toggle" | "reconnect" | "delete";
      server: Server;
    }) => {
      if (action === "delete") return api.deleteServer(server.id);
      if (action === "reconnect") return api.reconnectServer(server.id);
      if (!server.config) throw new Error("缺少服务配置，请刷新后重试");
      return api.updateServer(server.id, {
        config: {
          ...toJson(ServerConfigSchema, server.config),
          enabled: !server.config.enabled,
        },
      });
    },
    onSuccess: refresh,
  });
  return (
    <Flex vertical gap="middle">
      <Flex>
        <Button type="primary" onClick={() => setEditor({})}>
          添加 MCP 服务
        </Button>
      </Flex>
      {servers.isPending && <Spin aria-label="加载 MCP 服务" />}
      {servers.error && (
        <Alert
          type="error"
          title={servers.error.message}
          action={<Button onClick={() => void servers.refetch()}>重试</Button>}
        />
      )}
      {change.error && (
        <Alert type="error" showIcon title={change.error.message} />
      )}
      {servers.data?.items.map((server) => {
        const config = server.config;
        if (!config) return null;
        const connected = server.state === ConnectionState.CONNECTED;
        return (
          <Card size="small" key={server.id}>
            <Flex vertical gap="small">
              <Flex align="center" justify="space-between" wrap gap="small">
                <Flex align="center" wrap gap="small">
                  <Typography.Text strong>{config.name}</Typography.Text>
                  <Tag
                    color={
                      connected
                        ? "success"
                        : server.state === ConnectionState.FAILED
                          ? "error"
                          : server.state === ConnectionState.CONNECTING
                            ? "processing"
                            : "default"
                    }
                  >
                    {labels[server.state]}
                  </Tag>
                  <Typography.Text type="secondary">
                    {config.url ? "Streamable HTTP" : "stdio"}
                  </Typography.Text>
                  {server.hasCredentials && <Tag>已设置凭据</Tag>}
                </Flex>
                <Flex gap="small" wrap>
                  {config.enabled && (
                    <Button
                      size="small"
                      loading={server.state === ConnectionState.CONNECTING}
                      disabled={change.isPending}
                      onClick={() =>
                        change.mutate({ action: "reconnect", server })
                      }
                    >
                      重连
                    </Button>
                  )}
                  <Button
                    size="small"
                    disabled={change.isPending}
                    onClick={() => setEditor({ server })}
                  >
                    编辑
                  </Button>
                  <Button
                    size="small"
                    disabled={change.isPending}
                    onClick={() => change.mutate({ action: "toggle", server })}
                  >
                    {config.enabled ? "停用" : "启用"}
                  </Button>
                  <Popconfirm
                    title={"删除「" + config.name + "」及其凭据？"}
                    okText="删除服务"
                    cancelText="取消"
                    onConfirm={() =>
                      change.mutateAsync({ action: "delete", server })
                    }
                  >
                    <Button size="small" disabled={change.isPending} danger>
                      删除
                    </Button>
                  </Popconfirm>
                </Flex>
              </Flex>
              {server.error && (
                <Alert
                  showIcon
                  type={connected ? "warning" : "error"}
                  title={server.error}
                />
              )}
              {connected && (
                <Typography.Text type="secondary">
                  已发现 {server.tools.length} 个工具
                </Typography.Text>
              )}
              {server.tools.map((tool, i) => {
                const risk =
                  toJson(ToolPreviewSchema, tool).riskLevel ??
                  "TOOL_RISK_LEVEL_UNSPECIFIED";
                return (
                  <Flex key={tool.name + i} align="center" wrap gap="small">
                    <Typography.Text code>{tool.name}</Typography.Text>
                    <Tag
                      color={
                        risk === "TOOL_RISK_LEVEL_DANGEROUS"
                          ? "error"
                          : risk === "TOOL_RISK_LEVEL_WRITE"
                            ? "warning"
                            : "default"
                      }
                    >
                      {risks[risk]}
                    </Tag>
                  </Flex>
                );
              })}
            </Flex>
          </Card>
        );
      })}
      {editor && (
        <ServerEditor
          server={editor.server}
          onClose={() => setEditor(undefined)}
          onSaved={() => {
            setEditor(undefined);
            void refresh();
          }}
        />
      )}
    </Flex>
  );
}
