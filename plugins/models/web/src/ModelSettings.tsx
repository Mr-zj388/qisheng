import {
  CircuitState,
  type Model,
  type ProviderSettings,
} from "@qisheng/proto/models/v1/models_pb";
import type { ModelRef } from "@qisheng/proto/common/v1/conversation_item_pb";
import {
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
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
import { ModelEditor } from "./ModelEditor";
import { modelProtocols, ProviderEditor } from "./ProviderEditor";
import { RemoteModels } from "./RemoteModels";
import * as api from "./models.api";

const providerKey = ["models", "providers"];
const defaultKey = ["models", "default"];
const circuitLabels: Record<CircuitState, string> = {
  [CircuitState.UNSPECIFIED]: "状态未知",
  [CircuitState.CLOSED]: "未熔断",
  [CircuitState.OPEN]: "已熔断 · 后台请求暂停",
  [CircuitState.PROBE_READY]: "等待试探请求",
  [CircuitState.PROBING]: "正在试探",
};

type Editor =
  | {
      kind: "provider";
      settings?: ProviderSettings;
      resetConnection?: () => void;
    }
  | { kind: "model"; model: Model; ref: ModelRef }
  | { kind: "remote"; settings: ProviderSettings; id: string };

export function ModelSettings() {
  const client = useQueryClient();
  const [editor, setEditor] = useState<Editor>();
  const providers = useInfiniteQuery({
    queryKey: providerKey,
    initialPageParam: "",
    queryFn: ({ pageParam, signal }) => api.listProviders(pageParam, signal),
    getNextPageParam: (last) => last.nextCursor || undefined,
    refetchInterval: 5000,
  });
  const presets = useQuery({
    queryKey: ["models", "presets"],
    queryFn: ({ signal }) => api.listPresets(signal),
  });
  const defaultModel = useQuery({
    queryKey: defaultKey,
    queryFn: ({ signal }) => api.getDefaultModel(signal),
  });
  const refresh = async () => {
    await Promise.all([
      client.invalidateQueries({ queryKey: providerKey }),
      client.invalidateQueries({ queryKey: defaultKey }),
    ]);
  };
  const close = () => setEditor(undefined);
  const saved = () => {
    close();
    void refresh();
  };
  const entries = providers.data?.pages.flatMap((page) => page.items) ?? [];
  const error = providers.error ?? presets.error ?? defaultModel.error;
  const defaultRef = defaultModel.data?.model?.ref;
  return (
    <Flex vertical gap="middle">
      <Flex justify="space-between" align="center" wrap gap="small">
        <Button type="primary" onClick={() => setEditor({ kind: "provider" })}>
          添加模型服务
        </Button>
        <Typography.Text type="secondary">
          默认模型 {defaultModel.data?.model?.name ?? "未设置"}
        </Typography.Text>
      </Flex>
      {error && (
        <Alert
          type="error"
          title={error.message}
          action={
            <Button
              onClick={() => {
                void refresh();
                void presets.refetch();
              }}
            >
              重试
            </Button>
          }
        />
      )}
      {providers.isPending && <Spin aria-label="加载模型服务" />}
      {providers.isSuccess && entries.length === 0 && (
        <Typography.Text type="secondary">还没有模型服务。</Typography.Text>
      )}
      {entries.map(
        (settings) =>
          settings.provider && (
            <ProviderCard
              key={settings.provider.id + ":" + settings.revision}
              settings={settings}
              id={settings.provider.id}
              defaultRef={defaultRef}
              open={setEditor}
              refresh={refresh}
            />
          ),
      )}
      {providers.hasNextPage && (
        <Button
          loading={providers.isFetchingNextPage}
          onClick={() => void providers.fetchNextPage()}
        >
          加载更多服务
        </Button>
      )}
      {editor?.kind === "provider" && (
        <ProviderEditor
          settings={editor.settings}
          presets={presets.data?.items ?? []}
          onClose={close}
          onSaved={async () => {
            editor.resetConnection?.();
            await refresh();
            close();
          }}
        />
      )}
      {editor?.kind === "model" && (
        <ModelEditor
          model={editor.model}
          modelRef={editor.ref}
          onClose={close}
          onSaved={saved}
        />
      )}
      {editor?.kind === "remote" && (
        <RemoteModels
          id={editor.id}
          models={editor.settings.models}
          onClose={close}
          onSaved={saved}
        />
      )}
    </Flex>
  );
}

function ProviderCard({
  settings,
  id,
  defaultRef,
  open,
  refresh,
}: {
  settings: ProviderSettings;
  id: string;
  defaultRef?: ModelRef;
  open: (editor: Editor) => void;
  refresh: () => Promise<void>;
}) {
  const connection = useMutation({ mutationFn: () => api.testConnection(id) });
  const removeProvider = useMutation({
    mutationFn: () => api.deleteProvider(id),
    onSuccess: refresh,
  });
  const removeModel = useMutation({
    mutationFn: api.deleteModel,
    onSuccess: refresh,
  });
  const setDefault = useMutation({
    mutationFn: api.setDefaultModel,
    onSuccess: refresh,
  });
  const actionError =
    removeProvider.error ?? removeModel.error ?? setDefault.error;
  const result =
    connection.data?.revision === settings.revision
      ? connection.data
      : undefined;
  const connectionError = result?.error?.message ?? connection.error?.message;
  const isWorking =
    removeProvider.isPending || removeModel.isPending || setDefault.isPending;
  return (
    <Card
      size="small"
      title={settings.provider?.name}
      aria-label={settings.provider?.name}
    >
      <Flex vertical gap="small">
        <Flex gap="small" wrap>
          <Tag>
            {modelProtocols.find(
              (option) => option.value === settings.provider?.protocol,
            )?.label ?? "未知协议"}
          </Tag>
          <Tag>{settings.models.length} 个模型</Tag>
          <Tag
            color={
              settings.circuitState === CircuitState.CLOSED
                ? "success"
                : "warning"
            }
          >
            {circuitLabels[settings.circuitState]}
          </Tag>
          <Tag color={settings.hasApiKey ? "success" : "default"}>
            {settings.hasApiKey ? "API Key 已设置" : "API Key 未设置"}
          </Tag>
        </Flex>
        <Typography.Text type="secondary" style={{ overflowWrap: "anywhere" }}>
          {settings.provider?.baseUrl}
        </Typography.Text>
        <Flex gap="small" wrap>
          <Button
            disabled={isWorking}
            onClick={() =>
              open({
                kind: "provider",
                settings,
                resetConnection: connection.reset,
              })
            }
          >
            编辑服务
          </Button>
          <Button
            disabled={isWorking}
            onClick={() => open({ kind: "remote", settings, id })}
          >
            拉取远端模型
          </Button>
          <Button
            loading={connection.isPending}
            onClick={() => connection.mutate()}
          >
            测试连接
          </Button>
          <Popconfirm
            title="删除模型服务及其模型？"
            okText="删除"
            cancelText="取消"
            onConfirm={() =>
              removeProvider.mutateAsync().catch(() => undefined)
            }
          >
            <Button disabled={isWorking} danger>
              删除服务
            </Button>
          </Popconfirm>
        </Flex>
        {connectionError && <Alert type="error" title={connectionError} />}
        {result && !connectionError && (
          <Alert type="success" title="连接成功" />
        )}
        {actionError && <Alert type="error" title={actionError.message} />}
        {settings.models.map((model) => {
          const ref = model.ref;
          if (!ref) return null;
          const selected =
            defaultRef?.providerId === id && defaultRef.modelId === ref.modelId;
          return (
            <Card key={ref.modelId} size="small" aria-label={model.name}>
              <Flex gap="small" justify="space-between" align="center" wrap>
                <div>
                  <Typography.Text strong>{model.name}</Typography.Text>
                  {model.name !== ref.modelId && (
                    <Typography.Text type="secondary">
                      {" "}
                      {ref.modelId}
                    </Typography.Text>
                  )}
                  <div>
                    {selected && <Tag color="processing">默认模型</Tag>}
                    {!model.isEnabled && <Tag>已停用</Tag>}
                    {model.needsCapabilityConfirmation && (
                      <Tag color="warning">能力待确认</Tag>
                    )}
                  </div>
                </div>
                <Flex gap="small" wrap>
                  <Button
                    size="small"
                    disabled={isWorking}
                    onClick={() => open({ kind: "model", model, ref })}
                  >
                    编辑能力
                  </Button>
                  <Button
                    size="small"
                    disabled={isWorking || selected || !model.isEnabled}
                    onClick={() => setDefault.mutate(ref)}
                  >
                    设为默认
                  </Button>
                  <Popconfirm
                    title="删除此模型？"
                    okText="删除"
                    cancelText="取消"
                    onConfirm={() =>
                      removeModel.mutateAsync(ref).catch(() => undefined)
                    }
                  >
                    <Button size="small" disabled={isWorking} danger>
                      删除模型
                    </Button>
                  </Popconfirm>
                </Flex>
              </Flex>
            </Card>
          );
        })}
      </Flex>
    </Card>
  );
}
