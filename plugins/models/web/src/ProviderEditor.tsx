import {
  ModelProtocol,
  type ModelProtocolJson,
  type ProviderPreset,
  type ProviderSettings,
} from "@qisheng/proto/models/v1/models_pb";
import { useMutation } from "@tanstack/react-query";
import {
  Alert,
  Button,
  Checkbox,
  Form,
  Input,
  InputNumber,
  Modal,
  Select,
  Space,
} from "antd";
import type { JsonObject } from "@bufbuild/protobuf";
import * as api from "./models.api";

export const modelProtocols = [
  {
    value: ModelProtocol.CHAT_COMPLETIONS,
    label: "Chat Completions",
    json: "MODEL_PROTOCOL_CHAT_COMPLETIONS",
  },
  {
    value: ModelProtocol.RESPONSES,
    label: "OpenAI Responses",
    json: "MODEL_PROTOCOL_RESPONSES",
  },
  {
    value: ModelProtocol.ANTHROPIC_MESSAGES,
    label: "Anthropic Messages",
    json: "MODEL_PROTOCOL_ANTHROPIC_MESSAGES",
  },
  {
    value: ModelProtocol.GEMINI,
    label: "Gemini",
    json: "MODEL_PROTOCOL_GEMINI",
  },
] satisfies { value: ModelProtocol; label: string; json: ModelProtocolJson }[];

type ProviderFields = {
  preset: string;
  name: string;
  protocol: ModelProtocol;
  baseUrl: string;
  apiKey?: string;
  clearKey?: boolean;
  headers?: string;
  compatibility?: string;
  maxAttemptsBeforeOutput?: number | null;
  maxAttemptsAfterOutput?: number | null;
};

export function ProviderEditor({
  settings,
  presets,
  onClose,
  onSaved,
}: {
  settings?: ProviderSettings;
  presets: ProviderPreset[];
  onClose: () => void;
  onSaved: () => Promise<void>;
}) {
  const [form] = Form.useForm<ProviderFields>();
  const provider = settings?.provider;
  const selected = Form.useWatch("preset", form);
  const cleared = Form.useWatch("clearKey", form);
  const preset = presets.find(
    (item) => item.provider?.id === (provider?.preset ?? selected),
  );
  const save = useMutation({
    mutationFn: async () => {
      const values = form.getFieldsValue();
      const protocol = modelProtocols.find(
        (option) => option.value === values.protocol,
      );
      if (!protocol) throw new Error("请选择受支持的协议");
      const headers = Object.fromEntries(
        Object.entries(parseObject(values.headers, "附加请求头")).map(
          ([name, value]) => {
            if (typeof value !== "string")
              throw new Error("附加请求头的值必须是字符串");
            return [name, value];
          },
        ),
      );
      const payload = {
        name: values.name,
        protocol: protocol.json,
        baseUrl: values.baseUrl,
        headers,
        compatibility: parseObject(values.compatibility, "兼容开关"),
        retryPolicy: {
          maxAttemptsBeforeOutput: values.maxAttemptsBeforeOutput ?? undefined,
          maxAttemptsAfterOutput: values.maxAttemptsAfterOutput ?? undefined,
        },
      };
      if (provider) {
        await api.updateProvider(provider.id, {
          ...payload,
          apiKey: values.clearKey ? "" : values.apiKey || undefined,
        });
        return;
      }
      await api.createProvider({
        ...payload,
        preset: values.preset || undefined,
        apiKey: values.apiKey || undefined,
      });
    },
    onSuccess: onSaved,
  });
  function choosePreset(id: string) {
    const template = presets.find((item) => item.provider?.id === id)?.provider;
    form.setFieldsValue({
      name: template?.name ?? "",
      baseUrl: template?.baseUrl ?? "",
      protocol: template?.protocol ?? ModelProtocol.CHAT_COMPLETIONS,
    });
  }
  return (
    <Modal
      open
      title={provider ? "编辑模型服务" : "添加模型服务"}
      onCancel={onClose}
      footer={null}
      closable={!save.isPending}
      maskClosable={!save.isPending}
      keyboard={!save.isPending}
    >
      <Form<ProviderFields>
        form={form}
        layout="vertical"
        disabled={save.isPending}
        initialValues={{
          preset: provider?.preset ?? "",
          name: provider?.name ?? "",
          protocol: provider?.protocol ?? ModelProtocol.CHAT_COMPLETIONS,
          baseUrl: provider?.baseUrl ?? "",
          headers:
            provider?.headers && JSON.stringify(provider.headers, null, 2),
          compatibility:
            provider?.compatibility &&
            JSON.stringify(provider.compatibility, null, 2),
          maxAttemptsBeforeOutput:
            provider?.retryPolicy?.maxAttemptsBeforeOutput,
          maxAttemptsAfterOutput: provider?.retryPolicy?.maxAttemptsAfterOutput,
        }}
        onFinish={() => save.mutate()}
      >
        {!provider && (
          <Form.Item label="厂商预设" name="preset">
            <Select
              onChange={choosePreset}
              options={[
                { value: "", label: "手动配置" },
                ...presets.map((item) => ({
                  value: item.provider?.id,
                  label: item.provider?.name,
                })),
              ]}
            />
          </Form.Item>
        )}
        {!provider && preset && (
          <Form.Item label="预设模型">
            {preset.models.map((model) => model.name).join("、")}
          </Form.Item>
        )}
        <Form.Item
          label="服务名称"
          name="name"
          rules={[{ required: true, message: "请填写服务名称" }]}
        >
          <Input />
        </Form.Item>
        <Form.Item label="协议" name="protocol">
          <Select options={modelProtocols} />
        </Form.Item>
        <Form.Item
          label="服务地址"
          name="baseUrl"
          rules={[{ required: true, message: "请填写服务地址" }]}
        >
          <Input placeholder="https://example.com/v1" />
        </Form.Item>
        <Form.Item
          label="API Key"
          name="apiKey"
          extra={
            settings?.hasApiKey ? "已设置。留空保留当前密钥。" : "尚未设置"
          }
        >
          <Input.Password autoComplete="new-password" disabled={cleared} />
        </Form.Item>
        {settings?.hasApiKey && (
          <Form.Item name="clearKey" valuePropName="checked">
            <Checkbox>清除 API Key</Checkbox>
          </Form.Item>
        )}
        <details style={{ marginBottom: 16 }}>
          <summary>高级设置</summary>
          <Form.Item
            label="输出前最多重试次数"
            name="maxAttemptsBeforeOutput"
            extra="留空使用默认值 4，填 0 禁用。"
            rules={[
              {
                type: "integer",
                min: 0,
                max: 4,
                message: "请输入 0 至 4 的整数",
              },
            ]}
          >
            <InputNumber min={0} max={4} precision={0} />
          </Form.Item>
          <Form.Item
            label="输出后最多重试次数"
            name="maxAttemptsAfterOutput"
            extra="留空使用默认值 5，填 0 禁用。"
            rules={[
              {
                type: "integer",
                min: 0,
                max: 5,
                message: "请输入 0 至 5 的整数",
              },
            ]}
          >
            <InputNumber min={0} max={5} precision={0} />
          </Form.Item>
          <Form.Item
            label="附加请求头"
            name="headers"
            extra="填写非认证请求头的 JSON 对象。请勿填写密钥、令牌或其他凭据。"
          >
            <Input.TextArea rows={2} />
          </Form.Item>
          <Form.Item
            label="服务兼容开关"
            name="compatibility"
            extra="填写要覆盖预设的兼容开关 JSON 对象。"
          >
            <Input.TextArea
              rows={3}
              placeholder={
                preset?.provider?.compatibility &&
                JSON.stringify(preset.provider.compatibility, null, 2)
              }
            />
          </Form.Item>
        </details>
        {save.error && <Alert type="error" title={save.error.message} />}
        <Space>
          <Button type="primary" htmlType="submit" loading={save.isPending}>
            保存服务
          </Button>
          <Button autoInsertSpace={false} onClick={onClose}>
            取消
          </Button>
        </Space>
      </Form>
    </Modal>
  );
}

export function parseObject(
  text: string | undefined,
  label: string,
): JsonObject {
  if (!text?.trim()) return {};
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    throw new Error(label + "的 JSON 格式有误");
  }
  if (value === null || typeof value !== "object" || Array.isArray(value))
    throw new Error(label + "须为 JSON 对象");
  return value as JsonObject;
}
