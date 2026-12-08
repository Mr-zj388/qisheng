import { timestampMs } from "@bufbuild/protobuf/wkt";
import { PluginState } from "@qisheng/proto/kernel/v1/plugin_pb";
import type {
  PluginDependency,
  PluginStateChange,
} from "@qisheng/proto/kernel/v1/plugin_pb";
import type {
  ListPluginsResponse,
  PluginStatus,
} from "@qisheng/proto/system/v1/plugins_pb";

const minimumChartWidth = 640;
const minimumPhaseWidth = 4;

interface TimedChange {
  change: PluginStateChange;
  startMs: number;
  startX: number;
  waitingDependencies: PluginDependency[];
}

export interface PluginStateInterval extends TimedChange {
  endMs: number;
  endX: number;
}

function waitingDependencies(plugin: PluginStatus, running: Set<string>) {
  return plugin.dependencies.filter(
    (dependency) =>
      !dependency.optional &&
      !dependency.extensionPoint &&
      !dependency.providerPluginIds.some((id) => running.has(id)),
  );
}

/** 按内核序号回放状态，并在共享图轴上为每个阶段保留可见宽度。 */
export function calculatePluginTimeline(
  snapshot: ListPluginsResponse,
  observedAtMs: number,
) {
  const startedAtMs = snapshot.kernelStartedAt
    ? timestampMs(snapshot.kernelStartedAt)
    : observedAtMs;
  const rows: { plugin: PluginStatus; changes: TimedChange[] }[] =
    snapshot.plugins.map((plugin) => ({ plugin, changes: [] }));
  const events = rows.flatMap((row) =>
    row.plugin.stateChanges.flatMap((change) =>
      change.changedAt
        ? [
            {
              row,
              change,
              offsetMs: timestampMs(change.changedAt) - startedAtMs,
            },
          ]
        : [],
    ),
  );
  events.sort((a, b) =>
    a.change.sequence < b.change.sequence
      ? -1
      : a.change.sequence > b.change.sequence
        ? 1
        : 0,
  );

  const durationMs = events.reduce(
    (latest, { offsetMs }) => Math.max(latest, offsetMs),
    Math.max(0, observedAtMs - startedAtMs),
  );
  const reservedWidth = events.length * minimumPhaseWidth;
  const chartWidth = Math.max(minimumChartWidth, reservedWidth * 2 + 2);
  const timeWidth = chartWidth - reservedWidth - 2;
  const running = new Set(["kernel"]);
  const runningCritical = new Set<string>();
  const criticalCount = rows.filter(({ plugin }) => plugin.critical).length;
  let criticalReady: TimedChange | undefined;
  let startMs = 0;

  for (const [index, { row, change, offsetMs }] of events.entries()) {
    const { plugin } = row;
    // 序号代表真实的变更先后。系统时钟回拨时沿用上一个事件的时间。
    startMs = Math.max(startMs, offsetMs);
    const startX =
      1 +
      index * minimumPhaseWidth +
      Math.floor((startMs / Math.max(durationMs, 1)) * timeWidth);
    if (change.state === PluginState.RUNNING) running.add(plugin.id);
    else running.delete(plugin.id);
    const timedChange = {
      change,
      startMs,
      startX,
      waitingDependencies:
        change.state === PluginState.WAITING_DEPENDENCIES
          ? waitingDependencies(plugin, running)
          : [],
    };
    row.changes.push(timedChange);
    if (plugin.critical && !criticalReady) {
      if (running.has(plugin.id)) runningCritical.add(plugin.id);
      else runningCritical.delete(plugin.id);
      if (runningCritical.size === criticalCount) criticalReady = timedChange;
    }
  }

  const currentlyRunning = new Set([
    "kernel",
    ...snapshot.plugins
      .filter(({ state }) => state === PluginState.RUNNING)
      .map(({ id }) => id),
  ]);
  return {
    rows: rows.map(({ plugin, changes }) => ({
      plugin,
      intervals: changes.map((timedChange, index): PluginStateInterval => {
        const next = changes[index + 1];
        return {
          ...timedChange,
          endMs: next?.startMs ?? durationMs,
          endX: next?.startX ?? chartWidth - 1,
          waitingDependencies:
            !next &&
            timedChange.change.state === PluginState.WAITING_DEPENDENCIES
              ? waitingDependencies(plugin, currentlyRunning)
              : timedChange.waitingDependencies,
        };
      }),
    })),
    chartWidth,
    durationMs,
    criticalReadyMs: criticalReady?.startMs,
    criticalReadyX: criticalReady?.startX,
  };
}
