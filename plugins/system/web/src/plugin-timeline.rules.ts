import { timestampMs } from "@bufbuild/protobuf/wkt";
import { PluginState } from "@qisheng/proto/kernel/v1/plugin_pb";
import type { PluginStateChange } from "@qisheng/proto/kernel/v1/plugin_pb";
import type { ListPluginsResponse } from "@qisheng/proto/system/v1/plugins_pb";

export interface PluginStateInterval {
  change: PluginStateChange;
  startMs: number;
  endMs: number;
}

/** 把本次内核运行的状态记录投影到共享时间轴，最后一段延至快照时刻。 */
export function calculatePluginTimeline(
  snapshot: ListPluginsResponse,
  observedAtMs: number,
) {
  const startedAtMs = snapshot.kernelStartedAt
    ? timestampMs(snapshot.kernelStartedAt)
    : observedAtMs;
  let durationMs = Math.max(0, observedAtMs - startedAtMs);
  const criticalChanges: {
    id: string;
    change: PluginStateChange;
    startMs: number;
  }[] = [];
  let criticalCount = 0;

  const rows = snapshot.plugins.map((plugin) => {
    if (plugin.critical) criticalCount++;
    const changes = plugin.stateChanges.flatMap((change) => {
      if (!change.changedAt) return [];
      const startMs = Math.max(0, timestampMs(change.changedAt) - startedAtMs);
      const timedChange = { change, startMs };
      durationMs = Math.max(durationMs, startMs);
      if (plugin.critical)
        criticalChanges.push({ id: plugin.id, ...timedChange });
      return [timedChange];
    });
    return { plugin, changes };
  });

  const running = new Set<string>();
  let criticalReadyMs: number | undefined;
  criticalChanges.sort((left, right) =>
    left.change.sequence < right.change.sequence ? -1 : 1,
  );
  for (const { id, change, startMs } of criticalChanges) {
    if (change.state === PluginState.RUNNING) running.add(id);
    else running.delete(id);
    if (running.size === criticalCount) {
      criticalReadyMs = startMs;
      break;
    }
  }

  return {
    rows: rows.map(({ plugin, changes }) => ({
      plugin,
      intervals: changes.map(
        ({ change, startMs }, index): PluginStateInterval => ({
          change,
          startMs,
          endMs: Math.max(startMs, changes[index + 1]?.startMs ?? durationMs),
        }),
      ),
    })),
    durationMs,
    criticalReadyMs,
  };
}
