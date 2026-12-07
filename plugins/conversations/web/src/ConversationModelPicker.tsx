import type { ModelRef } from "@qisheng/proto/common/v1/conversation_item_pb";
import { useQuery } from "@tanstack/react-query";
import { Select } from "antd";
import { listModels } from "./conversations.api";
import {
  conversationReadRetries,
  isServiceUnavailable,
} from "./conversation-startup";

export function modelKey(ref?: ModelRef) {
  return ref && JSON.stringify([ref.providerId, ref.modelId]);
}

export function ConversationModelPicker({
  model,
  modelName,
  disabled,
  onChange,
}: {
  model?: ModelRef;
  modelName: string;
  disabled: boolean;
  onChange: (ref: ModelRef) => void;
}) {
  const models = useQuery({
    queryKey: ["conversations", "models"],
    queryFn: ({ signal }) => listModels(signal),
    ...conversationReadRetries,
  });
  const options =
    models.data?.items.flatMap((item) =>
      item.ref
        ? [
            {
              value: modelKey(item.ref),
              label: item.name + " · " + item.providerName,
              ref: item.ref,
              disabled: false,
            },
          ]
        : [],
    ) ?? [];
  const value = modelKey(model);
  if (model && !options.some((option) => option.value === value)) {
    options.unshift({
      value,
      label: modelName || model.modelId + "（不可用）",
      ref: model,
      disabled: true,
    });
  }
  return (
    <Select
      aria-label="会话模型"
      placeholder="选择模型"
      value={value}
      options={options}
      labelRender={({ label }) =>
        modelName || (model ? model.modelId + "（不可用）" : label)
      }
      status={models.isError ? "error" : undefined}
      notFoundContent={
        models.isError
          ? "无法读取模型，重新打开可重试"
          : isServiceUnavailable(models.failureReason)
            ? "正在等待会话服务启动…"
            : "没有可用的模型"
      }
      loading={models.isFetching}
      disabled={disabled}
      onOpenChange={(open) => {
        if (open) void models.refetch();
      }}
      onChange={(key) => {
        const selected = options.find((option) => option.value === key);
        if (selected) onChange(selected.ref);
      }}
    />
  );
}
