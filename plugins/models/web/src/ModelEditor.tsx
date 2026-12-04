import type { Model } from "@qisheng/proto/models/v1/models_pb";
import type { ModelRef } from "@qisheng/proto/common/v1/conversation_item_pb";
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
import * as api from "./models.api";
import { parseObject } from "./ProviderEditor";

type ModelFields = {
  name: string;
  contextWindowTokens: number;
  maxOutputTokens: number;
  supportsImageInput: boolean;
  supportsTools: boolean;
  thinkingLevels: string[];
  isEnabled: boolean;
  sortOrder: number;
  compatibility?: string;
  confirmCapabilities?: boolean;
};

export function ModelEditor({
  model,
  modelRef,
  onClose,
  onSaved,
}: {
  model: Model;
  modelRef: ModelRef;
  onClose: () => void;
  onSaved: () => void;
}) {
  const save = useMutation({
    mutationFn: (values: ModelFields) => {
      const base = model.baseCapabilities;
      const thinking = values.thinkingLevels ?? [];
      return api.updateModel(modelRef, {
        name: values.name,
        isEnabled: values.isEnabled,
        sortOrder: values.sortOrder,
        confirmCapabilities: values.confirmCapabilities,
        compatibility: parseObject(values.compatibility, "兼容开关"),
        capabilityOverrides: {
          contextWindowTokens:
            values.contextWindowTokens === base?.contextWindowTokens
              ? undefined
              : values.contextWindowTokens,
          maxOutputTokens:
            values.maxOutputTokens === base?.maxOutputTokens
              ? undefined
              : values.maxOutputTokens,
          supportsImageInput:
            values.supportsImageInput === base?.supportsImageInput
              ? undefined
              : values.supportsImageInput,
          supportsTools:
            values.supportsTools === base?.supportsTools
              ? undefined
              : values.supportsTools,
          thinking:
            thinking.length === base?.thinkingLevels.length &&
            thinking.every(
              (level, index) => level === base.thinkingLevels[index],
            )
              ? undefined
              : { levels: thinking },
        },
      });
    },
    onSuccess: onSaved,
  });

  return (
    <Modal
      open
      title="编辑模型能力"
      footer={null}
      onCancel={onClose}
      closable={!save.isPending}
      maskClosable={!save.isPending}
      keyboard={!save.isPending}
    >
      {model.needsCapabilityConfirmation && (
        <Alert
          type="warning"
          title="目录外模型，请核对能力"
          description="默认使用 32K 上下文、4K 输出，仅支持文本输入，关闭工具调用和思考。"
          showIcon
        />
      )}
      <Form<ModelFields>
        layout="vertical"
        disabled={save.isPending}
        initialValues={{
          ...model.capabilities,
          name: model.name,
          isEnabled: model.isEnabled,
          sortOrder: model.sortOrder,
          compatibility:
            model.compatibility && JSON.stringify(model.compatibility, null, 2),
        }}
        onFinish={(values) => save.mutate(values)}
      >
        <Form.Item label="模型显示名" name="name" rules={[{ required: true }]}>
          <Input />
        </Form.Item>
        <Space wrap>
          <Form.Item
            label="上下文窗口（token）"
            name="contextWindowTokens"
            rules={[{ required: true }]}
          >
            <InputNumber min={1} step={1} precision={0} />
          </Form.Item>
          <Form.Item
            label="输出上限（token）"
            name="maxOutputTokens"
            rules={[{ required: true }]}
          >
            <InputNumber min={1} step={1} precision={0} />
          </Form.Item>
          <Form.Item label="排序" name="sortOrder" rules={[{ required: true }]}>
            <InputNumber min={0} step={1} precision={0} />
          </Form.Item>
        </Space>
        <Space wrap>
          <Form.Item name="isEnabled" valuePropName="checked">
            <Checkbox>启用模型</Checkbox>
          </Form.Item>
          <Form.Item name="supportsImageInput" valuePropName="checked">
            <Checkbox>支持图片输入</Checkbox>
          </Form.Item>
          <Form.Item name="supportsTools" valuePropName="checked">
            <Checkbox>支持工具调用</Checkbox>
          </Form.Item>
        </Space>
        <Form.Item
          label="思考档位"
          name="thinkingLevels"
          extra="清空档位可关闭思考选项。"
        >
          <Select
            mode="tags"
            allowClear
            options={model.baseCapabilities?.thinkingLevels.map((value) => ({
              value,
            }))}
          />
        </Form.Item>
        {model.needsCapabilityConfirmation && (
          <Form.Item name="confirmCapabilities" valuePropName="checked">
            <Checkbox>我已核对模型能力</Checkbox>
          </Form.Item>
        )}
        <details style={{ marginBottom: 16 }}>
          <summary>高级设置</summary>
          <Form.Item
            label="模型兼容开关"
            name="compatibility"
            extra="填写要覆盖服务配置的兼容开关 JSON 对象。"
          >
            <Input.TextArea rows={3} />
          </Form.Item>
        </details>
        {save.error && <Alert type="error" title={save.error.message} />}
        <Space>
          <Button type="primary" htmlType="submit" loading={save.isPending}>
            保存模型
          </Button>
          <Button autoInsertSpace={false} onClick={onClose}>
            取消
          </Button>
        </Space>
      </Form>
    </Modal>
  );
}
