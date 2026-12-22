import type { GetSettingsResponse } from "@qisheng/proto/exa/v1/settings_pb";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Alert, Button, Checkbox, Form, Input, Space, Spin, Tag } from "antd";
import { useState } from "react";
import { getSettings, updateSettings } from "./exa.api";

const settingsKey = ["exa", "settings"] as const;
const defaultEndpoint = "https://mcp.exa.ai/mcp";

export function ExaSettings() {
  const settings = useQuery({
    queryKey: settingsKey,
    queryFn: ({ signal }) => getSettings(signal),
  });
  if (!settings.data) {
    return settings.isPending ? (
      <Spin aria-label="加载网页搜索设置" />
    ) : (
      <Alert
        type="error"
        showIcon
        title={settings.error?.message ?? "无法读取网页搜索设置"}
        action={<Button onClick={() => void settings.refetch()}>重试</Button>}
      />
    );
  }
  return <SettingsForm settings={settings.data} />;
}

function endpointError(endpoint: string) {
  if (!endpoint) return;
  if (
    !/^https?:\/\/[^/]/i.test(endpoint) ||
    /^https?:\/\/[^/]*@/i.test(endpoint) ||
    /[?#\\]/.test(endpoint) ||
    !URL.canParse(endpoint)
  ) {
    return "请填写不含凭据、查询串和片段的 HTTP 或 HTTPS 网址";
  }
  const { protocol, hostname } = new URL(endpoint);
  if (
    protocol === "http:" &&
    hostname !== "localhost" &&
    hostname !== "[::1]" &&
    !/^127(?:\.\d{1,3}){3}$/.test(hostname) &&
    !/^\[::ffff:7f[\da-f]{2}:[\da-f]{1,4}\]$/.test(hostname)
  ) {
    return "非回环地址的 Exa 端点必须使用 HTTPS";
  }
}

function SettingsForm({ settings }: { settings: GetSettingsResponse }) {
  const [draft, setDraft] = useState<string>();
  const [apiKey, setApiKey] = useState("");
  const [clear, setClear] = useState(false);
  const queryClient = useQueryClient();
  const endpoint = draft?.trim();
  const error = endpoint === undefined ? undefined : endpointError(endpoint);
  const save = useMutation({
    // 不把密钥作为 mutation 参数写入共享缓存。
    mutationFn: () =>
      updateSettings({
        apiKey: clear ? "" : apiKey.trim() || undefined,
        endpoint: endpoint === settings.endpoint ? undefined : endpoint,
      }),
    onSuccess: async () => {
      setApiKey("");
      setClear(false);
      setDraft(undefined);
      await queryClient.invalidateQueries({ queryKey: settingsKey });
    },
  });
  return (
    <Form
      layout="vertical"
      disabled={save.isPending}
      onChange={() => {
        if (save.isSuccess || save.isError) save.reset();
      }}
      onFinish={() => {
        if (!error) save.mutate();
      }}
    >
      <Form.Item
        label={
          <Space>
            Exa API Key
            <Tag color={settings.hasApiKey ? "success" : "default"}>
              {settings.hasApiKey ? "已配置密钥" : "未配置密钥"}
            </Tag>
          </Space>
        }
        htmlFor="exa-key"
        extra={
          settings.hasApiKey ? (
            <Checkbox
              checked={clear}
              onChange={(event) => {
                setClear(event.target.checked);
                setApiKey("");
              }}
            >
              清空已保存的密钥
            </Checkbox>
          ) : (
            "默认可免密钥搜索。共享或代理 IP 遇到限流时，可填写自己的密钥。"
          )
        }
      >
        <Input
          id="exa-key"
          aria-label="Exa API Key"
          type="password"
          autoComplete="new-password"
          value={apiKey}
          disabled={clear || save.isPending}
          placeholder={
            settings.hasApiKey ? "输入新密钥以更换，留空保留" : "选填"
          }
          onChange={(event) => setApiKey(event.target.value)}
        />
      </Form.Item>
      <Form.Item
        label="MCP 端点"
        htmlFor="exa-endpoint"
        validateStatus={error ? "error" : undefined}
        help={error}
        extra="留空恢复官方默认端点。密钥会随搜索请求发送到此地址，请只使用可信端点。"
      >
        <Input
          id="exa-endpoint"
          value={draft ?? settings.endpoint}
          placeholder={defaultEndpoint}
          allowClear
          onChange={(event) => setDraft(event.target.value)}
        />
      </Form.Item>
      <Space wrap>
        <Button type="primary" htmlType="submit" loading={save.isPending}>
          保存网页搜索设置
        </Button>
        {save.isSuccess && <span role="status">已保存并生效</span>}
      </Space>
      {save.error && <Alert type="error" showIcon title={save.error.message} />}
    </Form>
  );
}
