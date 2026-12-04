import type {
  Agent,
  UpdateDefaultAgentRequestJson,
} from "@qisheng/proto/agents/v1/agents_pb";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Alert, Button, Form, Input, Space, Spin } from "antd";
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
  const queryClient = useQueryClient();
  const save = useMutation({
    mutationFn: updateDefaultAgent,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: settingsKey }),
  });
  return (
    <Form<UpdateDefaultAgentRequestJson>
      layout="vertical"
      disabled={save.isPending}
      initialValues={{ systemPrompt: agent.systemPrompt }}
      onFinish={(settings) => save.mutate(settings)}
      onValuesChange={() => {
        if (save.isSuccess || save.isError) save.reset();
      }}
    >
      <Form.Item
        label="系统提示词"
        name="systemPrompt"
        extra={`${agent.name}会在之后发起的提问中使用这段提示词。留空可清除。`}
      >
        <Input.TextArea rows={5} />
      </Form.Item>
      <Space wrap>
        <Button type="primary" htmlType="submit" loading={save.isPending}>
          保存系统提示词
        </Button>
        {save.isSuccess && <span role="status">已保存</span>}
      </Space>
      {save.error && <Alert type="error" showIcon title={save.error.message} />}
    </Form>
  );
}
