import { fromJson } from "@bufbuild/protobuf";
import { ListPluginsResponseSchema } from "@qisheng/proto/system/v1/plugins_pb";
import { describe, expect, it } from "vitest";
import { calculatePluginTimeline } from "./plugin-timeline.rules";

const startedAt = "2026-12-08T00:00:00Z";
const observedAt = Date.parse("2026-12-08T00:00:10Z");

describe("启动时间线", () => {
  it("按状态变化切分等待、加载、运行、失败和停用区间，保留故障原因", () => {
    const snapshot = fromJson(ListPluginsResponseSchema, {
      kernelStartedAt: startedAt,
      plugins: [
        {
          id: "example",
          stateChanges: [
            {
              sequence: "1",
              state: "PLUGIN_STATE_WAITING_DEPENDENCIES",
              changedAt: "2026-12-08T00:00:00.001Z",
            },
            {
              sequence: "2",
              state: "PLUGIN_STATE_LOADING",
              changedAt: "2026-12-08T00:00:01Z",
            },
            {
              sequence: "3",
              state: "PLUGIN_STATE_RUNNING",
              changedAt: "2026-12-08T00:00:02Z",
            },
            {
              sequence: "4",
              state: "PLUGIN_STATE_FAILED",
              changedAt: "2026-12-08T00:00:05Z",
              reason: "插件进程退出",
            },
            {
              sequence: "5",
              state: "PLUGIN_STATE_DISABLED",
              changedAt: "2026-12-08T00:00:07Z",
            },
          ],
        },
      ],
    });
    const timeline = calculatePluginTimeline(snapshot, observedAt);
    expect(
      timeline.rows[0].intervals.map(({ startMs, endMs }) => [startMs, endMs]),
    ).toEqual([
      [1, 1000],
      [1000, 2000],
      [2000, 5000],
      [5000, 7000],
      [7000, 10000],
    ]);
    expect(timeline.rows[0].intervals[3].change.reason).toBe("插件进程退出");
    expect(timeline.durationMs).toBe(10000);
  });

  it("标记关键插件首次同时运行的时刻，保留此后的重新加载和恢复", () => {
    const snapshot = fromJson(ListPluginsResponseSchema, {
      kernelStartedAt: startedAt,
      plugins: [
        {
          id: "first",
          critical: true,
          stateChanges: [
            {
              sequence: "1",
              state: "PLUGIN_STATE_RUNNING",
              changedAt: "2026-12-08T00:00:01Z",
            },
            {
              sequence: "2",
              state: "PLUGIN_STATE_FAILED",
              changedAt: "2026-12-08T00:00:02Z",
            },
            {
              sequence: "4",
              state: "PLUGIN_STATE_LOADING",
              changedAt: "2026-12-08T00:00:04Z",
            },
            {
              sequence: "5",
              state: "PLUGIN_STATE_RUNNING",
              changedAt: "2026-12-08T00:00:05Z",
            },
          ],
        },
        {
          id: "second",
          critical: true,
          stateChanges: [
            {
              sequence: "3",
              state: "PLUGIN_STATE_RUNNING",
              changedAt: "2026-12-08T00:00:03Z",
            },
          ],
        },
        {
          id: "other",
          stateChanges: [
            {
              sequence: "6",
              state: "PLUGIN_STATE_FAILED",
              changedAt: "2026-12-08T00:00:06Z",
            },
          ],
        },
      ],
    });
    const timeline = calculatePluginTimeline(snapshot, observedAt);
    expect(timeline.criticalReadyMs).toBe(5000);
    expect(timeline.rows[0].intervals.map(({ startMs }) => startMs)).toEqual([
      1000, 2000, 4000, 5000,
    ]);
  });

  it("按内核序号重放乱序记录，时钟回拨时保持区间连续", () => {
    const snapshot = fromJson(ListPluginsResponseSchema, {
      kernelStartedAt: startedAt,
      plugins: [
        {
          id: "example",
          stateChanges: [
            {
              sequence: "2",
              state: "PLUGIN_STATE_LOADING",
              changedAt: "2026-12-08T00:00:05Z",
            },
            {
              sequence: "1",
              state: "PLUGIN_STATE_WAITING_DEPENDENCIES",
              changedAt: "2026-12-08T00:00:01Z",
            },
            {
              sequence: "3",
              state: "PLUGIN_STATE_RUNNING",
              changedAt: "2026-12-08T00:00:04Z",
            },
          ],
        },
      ],
    });
    const { rows } = calculatePluginTimeline(snapshot, observedAt);
    expect(
      rows[0].intervals.map(({ change, startMs, endMs }) => [
        change.sequence,
        startMs,
        endMs,
      ]),
    ).toEqual([
      [1n, 1000, 5000],
      [2n, 5000, 5000],
      [3n, 5000, 10000],
    ]);
  });

  it("运行一小时后连续的毫秒级启动区间仍具有独立宽度", () => {
    const snapshot = fromJson(ListPluginsResponseSchema, {
      kernelStartedAt: startedAt,
      plugins: [
        {
          id: "example",
          stateChanges: [
            {
              sequence: "1",
              state: "PLUGIN_STATE_WAITING_DEPENDENCIES",
              changedAt: "2026-12-08T00:00:00.010Z",
            },
            {
              sequence: "2",
              state: "PLUGIN_STATE_LOADING",
              changedAt: "2026-12-08T00:00:00.020Z",
            },
            {
              sequence: "3",
              state: "PLUGIN_STATE_RUNNING",
              changedAt: "2026-12-08T00:00:00.040Z",
            },
          ],
        },
      ],
    });
    const { rows } = calculatePluginTimeline(
      snapshot,
      Date.parse("2026-12-08T01:00:00Z"),
    );
    const [waiting, loading, running] = rows[0].intervals;
    expect(waiting.endX - waiting.startX).toBeGreaterThanOrEqual(4);
    expect(loading.endX - loading.startX).toBeGreaterThanOrEqual(4);
    expect(waiting.endX).toBe(loading.startX);
    expect(loading.endX).toBe(running.startX);
    expect(loading.endMs - loading.startMs).toBe(20);
  });

  it("历史等待排除当时已运行的提供方，当前等待只列仍未就绪的依赖", () => {
    const snapshot = fromJson(ListPluginsResponseSchema, {
      kernelStartedAt: startedAt,
      plugins: [
        {
          id: "storage",
          state: "PLUGIN_STATE_RUNNING",
          stateChanges: [
            {
              sequence: "1",
              state: "PLUGIN_STATE_RUNNING",
              changedAt: "2026-12-08T00:00:01Z",
            },
          ],
        },
        {
          id: "secrets",
          state: "PLUGIN_STATE_RUNNING",
          stateChanges: [
            {
              sequence: "4",
              state: "PLUGIN_STATE_RUNNING",
              changedAt: "2026-12-08T00:00:04Z",
            },
          ],
        },
        {
          id: "example",
          dependencies: [
            { serviceName: "storage", providerPluginIds: ["storage"] },
            { serviceName: "kernel", providerPluginIds: ["kernel"] },
            { serviceName: "secrets", providerPluginIds: ["secrets"] },
            { serviceName: "missing" },
            { serviceName: "optional", optional: true },
          ],
          stateChanges: [
            {
              sequence: "2",
              state: "PLUGIN_STATE_WAITING_DEPENDENCIES",
              changedAt: "2026-12-08T00:00:02Z",
            },
            {
              sequence: "3",
              state: "PLUGIN_STATE_WAITING_DEPENDENCIES",
              changedAt: "2026-12-08T00:00:03Z",
            },
          ],
        },
      ],
    });
    const { rows } = calculatePluginTimeline(snapshot, observedAt);
    expect(
      rows[2].intervals.map(({ waitingDependencies }) =>
        waitingDependencies.map(({ serviceName }) => serviceName),
      ),
    ).toEqual([["secrets", "missing"], ["missing"]]);
  });
});
