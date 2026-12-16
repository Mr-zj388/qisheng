import { AppPluginState, PluginState } from "@qisheng/ui-sdk";
import { useMutation } from "@tanstack/react-query";
import {
  Alert,
  Button,
  Card,
  ConfigProvider,
  Flex,
  Spin,
  Switch,
  Tag,
  Typography,
} from "antd";
import { useContext, useEffect, useId, useRef, useState } from "react";
import { PluginDependencyGraph } from "./PluginDependencyGraph";
import {
  PluginDependencies,
  PluginStateHistory,
  PluginStateTime,
} from "./PluginDetails";
import { PluginTimeline } from "./PluginTimeline";
import { getExecutionModeLabel } from "./plugin-presentation";
import { controlPlugin, previewDisablePlugin } from "./plugins.api";
import type { PluginControlAction } from "./plugins.api";
import styles from "./plugins.css?inline";
import { usePlugins } from "./usePlugins";

const columns = [
  "名称",
  "版本",
  "状态",
  "运行方式",
  "重启次数",
  "依赖",
  "状态变化",
  "操作",
];
const connectionLabels = {
  connecting: "正在连接状态流",
  connected: "实时更新",
  reconnecting: "状态流正在重连",
  closed: "状态流已断开",
};

export function PluginListPage() {
  const heading = useId();
  const confirmationHeading = useId();
  const dialog = useRef<HTMLDialogElement>(null);
  const { csp } = useContext(ConfigProvider.ConfigContext);
  const { query, connection } = usePlugins();
  const [confirmation, setConfirmation] = useState<{
    id: string;
    affected: string[];
  }>();
  const control = useMutation({
    mutationFn: async ({
      id,
      action,
    }: {
      id: string;
      action: PluginControlAction | "preview-disable";
    }) => {
      if (action !== "preview-disable") {
        await controlPlugin(id, action);
        return;
      }
      const { affectedPluginIds } = await previewDisablePlugin(id);
      if (affectedPluginIds.length) return { id, affected: affectedPluginIds };

      await controlPlugin(id, "disable");
    },
    onSuccess: async (result) => {
      if (!result) await query.refetch();
      setConfirmation(result);
    },
  });
  useEffect(() => {
    const element = dialog.current;
    if (confirmation && !element?.open) element?.showModal();
    if (!confirmation && element?.open) element.close();
  }, [confirmation]);

  function cancelDisable() {
    control.reset();
    setConfirmation(undefined);
  }

  const pluginName = (id: string) =>
    query.data?.plugins.find((plugin) => plugin.id === id)?.displayName || id;

  return (
    <section aria-labelledby={heading} className="plugins-page">
      <style nonce={csp?.nonce}>{styles}</style>
      <Flex vertical gap="middle">
        <Flex align="center" justify="space-between" wrap="wrap">
          <Typography.Title
            id={heading}
            level={1}
            className="plugins-page__heading"
          >
            插件
          </Typography.Title>
          {query.data && (
            <Tag
              role="status"
              color={connection === "connected" ? "success" : "warning"}
            >
              {connectionLabels[connection]}
            </Tag>
          )}
        </Flex>
        {query.isError && (
          <Alert
            type="error"
            title={`无法读取插件状态。${query.error.message}`}
            action={
              <Button
                autoInsertSpace={false}
                onClick={() => void query.refetch()}
              >
                重试
              </Button>
            }
          />
        )}
        {query.isPending && <Spin description="正在读取插件状态" />}
        {query.data && (
          <>
            <Card size="small">
              {/* Ant Design 表格的滚动条测量会插入不带 nonce 的样式。 */}
              <div
                className="plugins-page__scroll"
                tabIndex={0}
                role="region"
                aria-label="插件列表"
              >
                <table
                  aria-labelledby={heading}
                  className="plugins-page__table"
                >
                  <thead>
                    <tr>
                      {columns.map((title) => (
                        <th key={title} scope="col">
                          {title}
                        </th>
                      ))}
                    </tr>
                  </thead>
                  <tbody>
                    {query.data.plugins.map((plugin) => {
                      const latest = plugin.stateChanges.at(-1);
                      const enabled = plugin.state !== PluginState.DISABLED;
                      const busy =
                        control.isPending && control.variables.id === plugin.id;
                      const error =
                        control.isError && control.variables.id === plugin.id
                          ? control.error.message
                          : undefined;
                      const protectedReason = plugin.protected
                        ? plugin.critical
                          ? "组合中的关键插件受保护，不能停用"
                          : "插件管理入口受保护，不能停用"
                        : undefined;
                      return (
                        <tr key={plugin.id}>
                          <td>
                            <Typography.Text strong>
                              {plugin.displayName || plugin.id}
                            </Typography.Text>
                            <div>
                              <Typography.Text type="secondary" code>
                                {plugin.id}
                              </Typography.Text>
                            </div>
                            {plugin.description && (
                              <Typography.Text type="secondary">
                                {plugin.description}
                              </Typography.Text>
                            )}
                          </td>
                          <td>{plugin.version}</td>
                          <td>
                            <AppPluginState state={plugin.state} />
                          </td>
                          <td>
                            <Flex vertical gap="small" align="start">
                              <Tag className="plugins-page__mode">
                                {getExecutionModeLabel(plugin, "\n")}
                              </Tag>
                              {(plugin.critical || plugin.protected) && (
                                <Flex wrap="wrap">
                                  {plugin.critical && (
                                    <Tag color="gold">关键</Tag>
                                  )}
                                  {plugin.protected && <Tag>受保护</Tag>}
                                </Flex>
                              )}
                            </Flex>
                          </td>
                          <td>{plugin.restartCount}</td>
                          <td>
                            <PluginDependencies
                              dependencies={plugin.dependencies}
                            />
                          </td>
                          <td>
                            {latest ? (
                              <>
                                <PluginStateTime changedAt={latest.changedAt} />
                                <div className="plugins-page__reason plugins-page__reason--brief">
                                  {latest.reason}
                                </div>
                                <details>
                                  <summary>状态记录</summary>
                                  <PluginStateHistory
                                    stateChanges={plugin.stateChanges}
                                  />
                                </details>
                              </>
                            ) : (
                              "无"
                            )}
                          </td>
                          <td>
                            <Flex align="center" gap="small" wrap="wrap">
                              <span
                                title={protectedReason}
                                tabIndex={protectedReason ? 0 : undefined}
                              >
                                <Switch
                                  size="small"
                                  aria-label={`${plugin.id} 启用状态`}
                                  checked={enabled}
                                  loading={
                                    busy && control.variables.action !== "retry"
                                  }
                                  disabled={
                                    plugin.protected || control.isPending
                                  }
                                  onChange={(checked) =>
                                    control.mutate({
                                      id: plugin.id,
                                      action: checked
                                        ? "enable"
                                        : "preview-disable",
                                    })
                                  }
                                />
                              </span>
                              {plugin.state === PluginState.FAILED && (
                                <Button
                                  size="small"
                                  autoInsertSpace={false}
                                  loading={
                                    busy && control.variables.action === "retry"
                                  }
                                  disabled={control.isPending}
                                  onClick={() =>
                                    control.mutate({
                                      id: plugin.id,
                                      action: "retry",
                                    })
                                  }
                                >
                                  重试
                                </Button>
                              )}
                            </Flex>
                            {error && !confirmation && (
                              <Typography.Text type="danger" role="alert">
                                {error}
                              </Typography.Text>
                            )}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            </Card>
            <PluginDependencyGraph plugins={query.data.plugins} />
            <PluginTimeline
              snapshot={query.data}
              observedAtMs={query.dataUpdatedAt}
            />
          </>
        )}
      </Flex>
      {/* 原生对话框处理焦点和背景交互，避免锁定滚动时动态注入样式。 */}
      <dialog
        ref={dialog}
        aria-labelledby={confirmationHeading}
        className="plugins-page__dialog"
        onCancel={(event) => {
          event.preventDefault();
          if (!control.isPending) cancelDisable();
        }}
      >
        {confirmation && (
          <Card
            title={
              <h2
                id={confirmationHeading}
                className="plugins-page__section-title"
              >
                停用 {pluginName(confirmation.id)}
              </h2>
            }
          >
            <Flex vertical gap="middle">
              <Typography.Text>
                以下插件可能因缺少必需依赖而进入「等待依赖」。
              </Typography.Text>
              <Typography.Text>
                重新启用后，仅未被单独停用且无自身故障的下游会自动恢复。
              </Typography.Text>
              <ul className="plugins-page__list">
                {confirmation.affected.map((id) => {
                  const name = pluginName(id);
                  return (
                    <li key={id}>
                      {name}
                      {name !== id && (
                        <>
                          {" "}
                          · <code>{id}</code>
                        </>
                      )}
                    </li>
                  );
                })}
              </ul>
              {control.isError && (
                <Alert type="error" title={control.error.message} />
              )}
              <Flex justify="end" gap="small">
                <Button
                  autoInsertSpace={false}
                  disabled={control.isPending}
                  onClick={cancelDisable}
                >
                  取消
                </Button>
                <Button
                  danger
                  type="primary"
                  loading={control.isPending}
                  onClick={() =>
                    control.mutate({ id: confirmation.id, action: "disable" })
                  }
                >
                  确认停用
                </Button>
              </Flex>
            </Flex>
          </Card>
        )}
      </dialog>
    </section>
  );
}
