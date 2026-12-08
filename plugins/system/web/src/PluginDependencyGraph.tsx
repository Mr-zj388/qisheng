import { ExecutionMode, PluginState } from "@qisheng/proto/kernel/v1/plugin_pb";
import type { PluginStatus } from "@qisheng/proto/system/v1/plugins_pb";
import { AppPluginState, getPluginStatePresentation } from "@qisheng/ui-sdk";
import { Card, Flex, Tag, Typography, theme } from "antd";
import { useId, useMemo, useState } from "react";
import { PluginDependencies } from "./PluginDetails";
import {
  getExecutionModeLabel,
  getPluginStateColor,
} from "./plugin-presentation";
import {
  calculatePluginTopology,
  findPluginDependencyChain,
} from "./plugin-topology.rules";
import type { PluginDependencyKind } from "./plugin-topology.rules";

const nodeWidth = 166;
const nodeHeight = 80;
const layerGap = 84;
const rowGap = 20;
const graphPadding = 24;

const edgeKinds: Record<
  PluginDependencyKind,
  { label: string; dash?: string; inset: number }
> = {
  required: { label: "必需依赖", inset: -10 },
  optional: { label: "可选依赖", dash: "7 5", inset: 0 },
  extension: { label: "扩展点提供关系", dash: "8 4 2 4", inset: 10 },
};

interface Point {
  x: number;
  y: number;
}

function edgePath(from: Point, to: Point, inset: number) {
  const startY = from.y + nodeHeight / 2 + inset;
  const endY = to.y + nodeHeight / 2 + inset;
  if (from.x === to.x) {
    const x = from.x + nodeWidth;
    const loop = from.y === to.y;
    return `M ${x} ${startY - (loop ? 12 : 0)} C ${x + 38} ${startY - (loop ? 26 : 0)} ${x + 38} ${endY + (loop ? 26 : 0)} ${x + 4} ${endY}`;
  }
  const forward = from.x < to.x;
  const startX = from.x + (forward ? nodeWidth : 0);
  const endX = to.x + (forward ? -4 : nodeWidth + 4);
  const bend = (startX + endX) / 2;
  return `M ${startX} ${startY} C ${bend} ${startY} ${bend} ${endY} ${endX} ${endY}`;
}

export function PluginDependencyGraph({
  plugins,
}: {
  plugins: PluginStatus[];
}) {
  const { token } = theme.useToken();
  const arrow = useId();
  const [selectedId, setSelectedId] = useState<string>();
  const { layers, edges } = useMemo(
    () => calculatePluginTopology(plugins),
    [plugins],
  );
  const byId = new Map(plugins.map((plugin) => [plugin.id, plugin]));
  const positions = new Map<string, Point>();
  const rows = Math.max(...layers.map((layer) => layer.length));
  const width = graphPadding * 2 + layers.length * (nodeWidth + layerGap);
  const height = graphPadding * 2 + rows * (nodeHeight + rowGap) - rowGap;
  layers.forEach((layer, column) => {
    layer.forEach((id, row) =>
      positions.set(id, {
        x: graphPadding + column * (nodeWidth + layerGap),
        y:
          graphPadding +
          (row + (rows - layer.length) / 2) * (nodeHeight + rowGap),
      }),
    );
  });
  const selected = selectedId ? byId.get(selectedId) : undefined;
  const highlights =
    selectedId && positions.has(selectedId)
      ? findPluginDependencyChain(edges, selectedId)
      : undefined;

  return (
    <Card
      title={<h2 className="plugins-page__section-title">依赖关系图</h2>}
      size="small"
    >
      <Flex
        gap="middle"
        wrap="wrap"
        className="plugins-graph__legend"
        align="center"
      >
        {Object.entries(edgeKinds).map(([kind, { label, dash }]) => (
          <Flex key={kind} gap="small" align="center">
            <svg width="30" height="12" aria-hidden="true">
              <line
                x1="1"
                x2="29"
                y1="6"
                y2="6"
                stroke={token.colorTextSecondary}
                strokeDasharray={dash}
                strokeWidth="1.5"
              />
            </svg>
            <Typography.Text type="secondary">{label}</Typography.Text>
          </Flex>
        ))}
      </Flex>
      <div
        className="plugins-page__scroll"
        tabIndex={0}
        role="region"
        aria-label="依赖关系图画布"
      >
        <svg
          aria-label="插件依赖关系图"
          role="group"
          viewBox={`0 0 ${width} ${height}`}
          width={width}
          height={height}
        >
          <defs>
            <marker
              id={arrow}
              viewBox="0 0 8 8"
              markerWidth="6"
              markerHeight="6"
              refX="7"
              refY="4"
              orient="auto-start-reverse"
            >
              <path d="M 0 0 L 8 4 L 0 8 Z" fill="context-stroke" />
            </marker>
          </defs>
          {edges.map((edge) => {
            const from = positions.get(edge.provider);
            const to = positions.get(edge.consumer);
            if (!from || !to) return null;
            const active = highlights?.edges.has(edge) ?? false;
            const { label, inset, dash } = edgeKinds[edge.kind];
            return (
              <path
                key={`${edge.provider}:${edge.consumer}:${edge.kind}`}
                data-provider={edge.provider}
                data-consumer={edge.consumer}
                data-edge-kind={edge.kind}
                data-highlighted={active}
                d={edgePath(from, to, inset)}
                fill="none"
                stroke={active ? token.colorPrimary : token.colorTextTertiary}
                strokeWidth={active ? 2.5 : 1.5}
                strokeDasharray={dash}
                opacity={highlights && !active ? 0.16 : 1}
                markerEnd={`url(#${arrow})`}
              >
                <title>{`${edge.provider} → ${edge.consumer} · ${label} · ${edge.services.join("、")}`}</title>
              </path>
            );
          })}
          {[...positions].map(([id, { x, y }]) => {
            const plugin = byId.get(id);
            const state = plugin?.state ?? PluginState.RUNNING;
            const mode = getExecutionModeLabel(
              plugin ?? { executionMode: ExecutionMode.IN_PROCESS, pid: 0 },
            );
            const stateLabel = getPluginStatePresentation(state).label;
            const pressed = id === selectedId;
            const select = () => setSelectedId(pressed ? undefined : id);
            return (
              <g
                key={id}
                transform={`translate(${x} ${y})`}
                role="button"
                tabIndex={0}
                aria-label={id}
                aria-pressed={pressed}
                className="plugins-graph__node"
                onClick={select}
                onKeyDown={(event) => {
                  if (event.key !== "Enter" && event.key !== " ") return;
                  event.preventDefault();
                  select();
                }}
              >
                <title>{`${id} · ${stateLabel} · ${mode}`}</title>
                <rect
                  width={nodeWidth}
                  height={nodeHeight}
                  rx={token.borderRadiusLG}
                  fill={pressed ? token.colorPrimaryBg : token.colorBgContainer}
                  stroke={pressed ? token.colorPrimary : token.colorBorder}
                  strokeWidth={pressed ? 2 : 1}
                />
                <g opacity={highlights && !highlights.nodes.has(id) ? 0.35 : 1}>
                  <text
                    x="12"
                    y="22"
                    fill={token.colorText}
                    fontSize={token.fontSize}
                    fontWeight={token.fontWeightStrong}
                  >
                    {id.length > 19 ? `${id.slice(0, 18)}…` : id}
                  </text>
                  <circle
                    cx="17"
                    cy="40"
                    r="4"
                    fill={getPluginStateColor(state, token)}
                  />
                  <text
                    x="29"
                    y="44"
                    fill={token.colorTextSecondary}
                    fontSize={token.fontSizeSM}
                  >
                    {stateLabel}
                  </text>
                  <rect
                    x="12"
                    y="53"
                    width={nodeWidth - 24}
                    height="19"
                    rx={token.borderRadiusSM}
                    fill={token.colorFillSecondary}
                  />
                  <text
                    x="19"
                    y="67"
                    fill={token.colorText}
                    fontSize={token.fontSizeSM}
                  >
                    {mode}
                  </text>
                </g>
              </g>
            );
          })}
        </svg>
      </div>
      {highlights && (
        <section aria-label="插件详情" className="plugins-graph__details">
          <Flex gap="small" align="center" wrap="wrap">
            <Typography.Text strong>
              {selected?.displayName || selectedId}
            </Typography.Text>
            {selected?.displayName && (
              <Typography.Text code>{selected.id}</Typography.Text>
            )}
            <AppPluginState state={selected?.state ?? PluginState.RUNNING} />
            {selected && <Tag>{getExecutionModeLabel(selected)}</Tag>}
          </Flex>
          {selected ? (
            <>
              {selected.description && (
                <Typography.Paragraph type="secondary">
                  {selected.description}
                </Typography.Paragraph>
              )}
              <Typography.Text strong>声明的依赖</Typography.Text>
              <PluginDependencies dependencies={selected.dependencies} />
            </>
          ) : (
            <Typography.Text type="secondary">内核提供的服务</Typography.Text>
          )}
          <ul className="plugins-page__list">
            {edges
              .filter((edge) => edge.provider === selectedId)
              .map(({ consumer, services, kind }) => (
                <li key={`${consumer}:${kind}`}>
                  {consumer} · {services.join("、")}
                </li>
              ))}
          </ul>
        </section>
      )}
    </Card>
  );
}
