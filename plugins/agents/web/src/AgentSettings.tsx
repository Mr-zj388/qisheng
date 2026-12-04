import type {
  Agent,
  GetDefaultAgentResponse,
} from "@qisheng/proto/agents/v1/agents_pb";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Alert, Button, Form, Input, Space, Spin } from "antd";
import { useId, useState } from "react";
import { getDefaultAgent, updateDefaultAgent } from "./agents.api";

const settingsKey = ["agents", "default"] as const;

export function AgentSettings() {
  const settings = useQuery({
    queryKey: settingsKey,
    queryFn: ({ signal }) => getDefaultAgent(signal),
  });
  if (!settings.data?.agent) {
    return settings.isPending ? (
      <Spin aria-label="加载智能体设置" />
    ) : (
      <Alert
        type="error"
        showIcon
        title={settings.error?.message ?? "无法读取默认智能体"}
        action={<Button onClick={() => void settings.refetch()}>重试</Button>}
      />
    );
  }
  return <AgentSettingsForm agent={settings.data.agent} />;
}

function AgentSettingsForm({ agent }: { agent: Agent }) {
  const inputId = useId();
  const [draft, setDraft] = useState<string>();
  const queryClient = useQueryClient();
  const save = useMutation({
    mutationFn: (systemPrompt: string) => updateDefaultAgent({ systemPrompt }),
    onSuccess: (_, systemPrompt) => {
      queryClient.setQueryData<GetDefaultAgentResponse>(
        settingsKey,
        (settings) =>
          settings?.agent
            ? { ...settings, agent: { ...settings.agent, systemPrompt } }
            : settings,
      );
      setDraft(undefined);
      return queryClient.invalidateQueries({ queryKey: settingsKey });
    },
  });
  return (
    <Form
      layout="vertical"
      disabled={save.isPending}
      onFinish={() => {
        if (draft !== undefined) save.mutate(draft);
      }}
    >
      <Form.Item
        label="系统提示词"
        htmlFor={inputId}
        extra={`${agent.name}会在之后发起的提问中使用这段提示词。留空可清除。`}
      >
        <Input.TextArea
          id={inputId}
          rows={5}
          value={draft ?? agent.systemPrompt}
          onChange={(event) => {
            setDraft(event.target.value);
            if (save.isSuccess || save.isError) save.reset();
          }}
        />
      </Form.Item>
      <Space wrap>
        <Button
          type="primary"
          htmlType="submit"
          loading={save.isPending}
          disabled={draft === undefined}
        >
          保存系统提示词
        </Button>
        {save.isSuccess && <span role="status">已保存</span>}
      </Space>
      {save.error && <Alert type="error" showIcon title={save.error.message} />}
    </Form>
  );
}
