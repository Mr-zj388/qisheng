import { PluginState } from "@qisheng/proto/kernel/v1/plugin_pb";
import type { ListPluginsResponse } from "@qisheng/proto/system/v1/plugins_pb";
import { AppPluginState, getPluginStatePresentation } from "@qisheng/ui-sdk";
import { Card, Flex, Tag, Typography, theme } from "antd";
import { useId, useMemo } from "react";
import { PluginStateHistory, PluginStateTime } from "./PluginDetails";
import { formatDuration, getPluginStateColor } from "./plugin-presentation";
import { calculatePluginTimeline } from "./plugin-timeline.rules";

const chartHeight = 24;
const primaryStates = [
  PluginState.WAITING_DEPENDENCIES,
  PluginState.LOADING,
  PluginState.RUNNING,
  PluginState.FAILED,
  PluginState.DISABLED,
];

export function PluginTimeline({
  snapshot,
  observedAtMs,
}: {
  snapshot: ListPluginsResponse;
  observedAtMs: number;
}) {
  const { token } = theme.useToken();
  const title = useId();
  const { rows, chartWidth, durationMs, criticalReadyMs, criticalReadyX } =
    useMemo(
      () => calculatePluginTimeline(snapshot, observedAtMs),
      [snapshot, observedAtMs],
    );

  return (
    <section aria-labelledby={title}>
      <Card
        title={
          <h2 id={title} className="plugins-page__section-title">
            启动时间线
          </h2>
        }
        size="small"
      >
        <Flex
          justify="space-between"
          wrap="wrap"
          gap="small"
          className="plugins-timeline__meta"
        >
          <Typography.Text type="secondary">
            内核启动 <PluginStateTime changedAt={snapshot.kernelStartedAt} />
          </Typography.Text>
          {criticalReadyMs === undefined ? (
            <Tag>
              {snapshot.plugins.some(({ critical }) => critical)
                ? "关键插件尚未全部就绪"
                : "未配置关键插件"}
            </Tag>
          ) : (
            <Tag color="success">
              关键插件全部就绪 · +{formatDuration(criticalReadyMs)}
            </Tag>
          )}
        </Flex>
        <Flex wrap="wrap" className="plugins-timeline__legend">
          {primaryStates.map((state) => (
            <AppPluginState key={state} state={state} />
          ))}
        </Flex>
        <div
          className="plugins-page__scroll"
          tabIndex={0}
          aria-label="启动时间线画布"
          role="region"
        >
          <div className="plugins-timeline__canvas">
            <div className="plugins-timeline__row">
              <Typography.Text type="secondary">插件</Typography.Text>
              <Flex
                className="plugins-timeline__ticks"
                justify="space-between"
                gap="small"
              >
                <span>0 ms</span>
                <span>短阶段已放大，悬停或展开可查看实际耗时</span>
                <span>{formatDuration(durationMs)}</span>
              </Flex>
            </div>
            {rows.map(({ plugin, intervals }) => {
              const hasFailure = intervals.some(
                ({ change }) => change.state === PluginState.FAILED,
              );
              return (
                <details
                  className="plugins-timeline__row-details"
                  key={plugin.id}
                >
                  <summary className="plugins-timeline__row">
                    <span
                      className="plugins-timeline__name"
                      aria-label={`${plugin.id} 状态变更明细`}
                    >
                      <code>{plugin.id}</code>
                      {hasFailure && (
                        <span
                          className="plugins-timeline__failure"
                          title="有故障记录"
                        >
                          !
                        </span>
                      )}
                    </span>
                    <svg
                      aria-label={`${plugin.id} 状态区间`}
                      role="img"
                      className="plugins-timeline__chart"
                      viewBox={`0 0 ${chartWidth} ${chartHeight}`}
                      preserveAspectRatio="none"
                      width={chartWidth}
                      height={chartHeight}
                    >
                      <rect
                        width={chartWidth}
                        height={chartHeight}
                        rx="3"
                        fill={token.colorFillSecondary}
                      />
                      {intervals.map(
                        ({ change, startMs, endMs, startX, endX }) => (
                          <rect
                            key={change.sequence.toString()}
                            x={startX}
                            y="4"
                            height="16"
                            width={endX - startX}
                            fill={getPluginStateColor(change.state, token)}
                          >
                            <title>{`${getPluginStatePresentation(change.state).label} · +${formatDuration(startMs)} · 持续 ${formatDuration(endMs - startMs)}`}</title>
                          </rect>
                        ),
                      )}
                      {criticalReadyMs !== undefined &&
                        criticalReadyX !== undefined && (
                          <line
                            x1={criticalReadyX}
                            x2={criticalReadyX}
                            y1="0"
                            y2={chartHeight}
                            stroke={token.colorText}
                            strokeWidth="1"
                            strokeDasharray="3 2"
                          >
                            <title>{`关键插件全部就绪 · +${formatDuration(criticalReadyMs)}`}</title>
                          </line>
                        )}
                    </svg>
                  </summary>
                  <div className="plugins-timeline__history">
                    <Typography.Text strong>
                      {hasFailure ? "状态变更与故障原因" : "状态变更"}
                    </Typography.Text>
                    <PluginStateHistory
                      stateChanges={plugin.stateChanges}
                      intervals={intervals}
                    />
                  </div>
                </details>
              );
            })}
          </div>
        </div>
      </Card>
    </section>
  );
}
