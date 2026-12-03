import { timestampDate } from "@bufbuild/protobuf/wkt";
import type { PluginStatus } from "@qisheng/proto/system/v1/plugins_pb";
import { ApiError, AppPluginState } from "@qisheng/ui-sdk";
import { useQuery } from "@tanstack/react-query";
import { Alert, Button, Card, Spin, Typography, theme } from "antd";
import { useId } from "react";
import type { CSSProperties, ReactNode } from "react";
import { listPlugins } from "./plugins.api";

const columns: {
  title: string;
  render: (plugin: PluginStatus) => ReactNode;
}[] = [
  {
    title: "名称",
    render: (plugin) => (
      <>
        <Typography.Text strong>
          {plugin.displayName || plugin.id}
        </Typography.Text>
        {plugin.displayName && (
          <div>
            <Typography.Text type="secondary" code>
              {plugin.id}
            </Typography.Text>
          </div>
        )}
        {plugin.description && (
          <Typography.Text type="secondary">
            {plugin.description}
          </Typography.Text>
        )}
      </>
    ),
  },
  { title: "版本", render: ({ version }) => version },
  {
    title: "状态",
    render: ({ state }) => <AppPluginState state={state} />,
  },
  {
    title: "依赖",
    render: ({ dependencies }) =>
      dependencies.length ? (
        <ul>
          {dependencies.map((dependency) => (
            <li key={dependency.serviceName}>
              <code>{dependency.serviceName}</code>
              <div>
                {dependency.providerPluginIds.join("、") || "无提供方"} ·{" "}
                {dependency.optional ? "可选" : "必需"}
              </div>
            </li>
          ))}
        </ul>
      ) : (
        "无"
      ),
  },
  {
    title: "状态变化",
    render: ({ stateChanges }) => {
      const latest = stateChanges.at(-1);
      return latest ? (
        <>
          <StateChangeTime changedAt={latest.changedAt} />
          <div>{latest.reason}</div>
          <details>
            <summary>状态记录</summary>
            <ul>
              {[...stateChanges].reverse().map((change) => (
                <li key={change.sequence.toString()}>
                  <AppPluginState state={change.state} />
                  <StateChangeTime changedAt={change.changedAt} />
                  {change.reason && <div>{change.reason}</div>}
                </li>
              ))}
            </ul>
          </details>
        </>
      ) : (
        "无"
      );
    },
  },
];

function StateChangeTime({
  changedAt,
}: {
  changedAt: PluginStatus["stateChanges"][number]["changedAt"];
}) {
  if (!changedAt) return null;
  const time = timestampDate(changedAt);
  return (
    <time dateTime={time.toISOString()}>
      {time.toLocaleString("zh-CN", { hour12: false })}
    </time>
  );
}

export function PluginListPage() {
  const heading = useId();
  const { token } = theme.useToken();
  const cellStyle: CSSProperties = {
    padding: token.paddingSM,
    borderBottom: `1px solid ${token.colorBorderSecondary}`,
    textAlign: "start",
    verticalAlign: "top",
  };
  const query = useQuery({
    queryKey: ["system", "plugins"],
    queryFn: ({ signal }) => listPlugins(signal),
    refetchInterval: 2000,
    retry: (count, error) =>
      !(error instanceof ApiError && error.status === 401) && count < 2,
  });
  return (
    <section aria-labelledby={heading}>
      <Typography.Title id={heading} level={1}>
        插件
      </Typography.Title>
      {query.isError && (
        <Alert
          type="error"
          title={`无法读取插件状态。${query.error.message}`}
          action={<Button onClick={() => void query.refetch()}>重试</Button>}
        />
      )}
      {query.isPending && <Spin description="正在读取插件状态" />}
      {query.data && (
        <Card size="small">
          {/* Ant Design 表格的滚动条测量会插入不带 nonce 的样式。 */}
          <div style={{ overflowX: "auto" }}>
            <table
              aria-labelledby={heading}
              style={{ width: "100%", borderCollapse: "collapse" }}
            >
              <thead>
                <tr>
                  {columns.map(({ title }) => (
                    <th key={title} scope="col" style={cellStyle}>
                      {title}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {query.data.plugins.map((plugin) => (
                  <tr key={plugin.id}>
                    {columns.map(({ title, render }) => (
                      <td key={title} style={cellStyle}>
                        {render(plugin)}
                      </td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}
    </section>
  );
}
