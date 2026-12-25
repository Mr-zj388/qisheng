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
    gcTime: 0,
    retry: false,
  });
  if (settings.isError || !settings.data?.endpoint) {
    return settings.isPending ? (
      <Spin aria-label="加载网页搜索设置" />
    ) : (
      <Alert
        type="error"
        showIcon
        title="无法读取网页搜索设置"
        description={settings.error?.message}
        action={<Button onClick={() => void settings.refetch()}>重试</Button>}
      />
    );
  }
  return <SettingsForm settings={settings.data} />;
}

function endpointError(endpoint: string) {
  if (!endpoint) return;
  // 浏览器会把 127.1 等简写规范化为 127.0.0.1，先检查用户输入的原始地址。
  const parts =
    /^(https?):\/\/(\[[^\]]+\]|[^/:@?#]+)(?::([^/?#@]*))?(?:\/|$)/i.exec(
      endpoint,
    );
  const invalid = "请填写不含凭据、查询串和片段的 HTTP 或 HTTPS 网址";
  if (!parts || /[?#\\]/.test(endpoint)) return invalid;
  const [, scheme, host, port] = parts;
  if (
    port !== undefined &&
    (!/^\d+$/.test(port) || Number(port) < 1 || Number(port) > 65535)
  ) {
    return "端口必须是 1 到 65535 的十进制整数";
  }
  const loopbackIPv4 =
    /^127(?:\.(?:0|[1-9]\d{0,2})){3}$/.test(host) &&
    host.split(".").every((part) => Number(part) <= 255);
  if (
    scheme.toLowerCase() === "http" &&
    host.toLowerCase() !== "localhost" &&
    host !== "[::1]" &&
    !loopbackIPv4
  ) {
    return "非回环地址的 Exa 端点必须使用 HTTPS";
  }
  if (!URL.canParse(endpoint)) return invalid;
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
    onSuccess: (saved) => {
      queryClient.setQueryData(settingsKey, saved);
      setApiKey("");
      setClear(false);
      setDraft(undefined);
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
