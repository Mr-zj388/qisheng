import { timestampDate } from "@bufbuild/protobuf/wkt";
import type { PluginStatus } from "@qisheng/proto/system/v1/plugins_pb";
import { AppPluginState } from "@qisheng/ui-sdk";
import { Space, Typography } from "antd";
import { formatDuration } from "./plugin-presentation";
import type { PluginStateInterval } from "./plugin-timeline.rules";

export function PluginDependencies({
  dependencies,
}: Pick<PluginStatus, "dependencies">) {
  if (!dependencies.length)
    return <Typography.Text type="secondary">无</Typography.Text>;

  return (
    <ul className="plugins-page__list">
      {dependencies.map((dependency) => (
        <li key={dependency.serviceName}>
          <code>{dependency.serviceName}</code>
          <div>
            {dependency.providerPluginIds.join("、") || "无提供方"} ·{" "}
            {dependency.extensionPoint
              ? "扩展点"
              : dependency.optional
                ? "可选"
                : "必需"}
          </div>
        </li>
      ))}
    </ul>
  );
}

export function PluginStateTime({
  changedAt,
}: Pick<PluginStatus["stateChanges"][number], "changedAt">) {
  if (!changedAt) return null;
  const time = timestampDate(changedAt);
  return (
    <time dateTime={time.toISOString()}>
      {time.toLocaleString("zh-CN", {
        dateStyle: "short",
        timeStyle: "medium",
        hour12: false,
      })}
    </time>
  );
}

export function PluginStateHistory({
  stateChanges,
  intervals,
}: Pick<PluginStatus, "stateChanges"> & {
  intervals?: PluginStateInterval[];
}) {
  if (!stateChanges.length)
    return <Typography.Text type="secondary">无状态记录</Typography.Text>;
  const durations = new Map(
    intervals?.map(({ change, startMs, endMs }) => [
      change.sequence,
      endMs - startMs,
    ]),
  );

  return (
    <ol className="plugins-page__list plugins-page__history">
      {[...stateChanges].reverse().map((change) => {
        const duration = durations.get(change.sequence);
        return (
          <li key={change.sequence.toString()}>
            <Space wrap>
              <AppPluginState state={change.state} />
              <PluginStateTime changedAt={change.changedAt} />
              {duration !== undefined && (
                <Typography.Text type="secondary">
                  持续 {formatDuration(duration)}
                </Typography.Text>
              )}
            </Space>
            {change.reason && (
              <div className="plugins-page__reason">{change.reason}</div>
            )}
          </li>
        );
      })}
    </ol>
  );
}
