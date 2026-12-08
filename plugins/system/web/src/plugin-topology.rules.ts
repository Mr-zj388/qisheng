import type { PluginStatus } from "@qisheng/proto/system/v1/plugins_pb";

const kernelId = "kernel";

export type PluginDependencyKind = "required" | "optional" | "extension";

export interface PluginDependencyEdge {
  provider: string;
  consumer: string;
  kind: PluginDependencyKind;
  services: string[];
}

/** 普通服务依赖经内核检验为无环图。扩展点允许形成回路，不参与分层。 */
export function calculatePluginTopology(plugins: PluginStatus[]) {
  const ids = [kernelId, ...plugins.map(({ id }) => id).sort()];
  const knownIds = new Set(ids);
  const connections = new Map<string, PluginDependencyEdge>();
  for (const { id: consumer, dependencies } of plugins) {
    for (const dependency of dependencies) {
      const kind = dependency.extensionPoint
        ? "extension"
        : dependency.optional
          ? "optional"
          : "required";
      for (const provider of dependency.providerPluginIds) {
        if (!knownIds.has(provider)) continue;
        const key = `${provider}:${consumer}:${kind}`;
        const edge = connections.get(key);
        if (edge) edge.services.push(dependency.serviceName);
        else
          connections.set(key, {
            provider,
            consumer,
            kind,
            services: [dependency.serviceName],
          });
      }
    }
  }

  const edges = [...connections.values()];
  const layerById = new Map<string, number>();
  function layerOf(id: string): number {
    const assigned = layerById.get(id);
    if (assigned !== undefined) return assigned;

    let layer = 0;
    for (const edge of edges) {
      if (edge.consumer === id && edge.kind !== "extension") {
        layer = Math.max(layer, layerOf(edge.provider) + 1);
      }
    }
    layerById.set(id, layer);
    return layer;
  }

  const layers: string[][] = [];
  for (const id of ids) (layers[layerOf(id)] ??= []).push(id);
  return { layers, edges };
}

/** 分别沿提供方和使用方前进，避免通过共同依赖串到同级插件。 */
export function findPluginDependencyChain(
  edges: PluginDependencyEdge[],
  id: string,
) {
  const nodes = new Set([id]);
  const chainEdges = new Set<PluginDependencyEdge>();
  for (const direction of ["provider", "consumer"] as const) {
    const visited = new Set([id]);
    const pending = [id];
    for (const current of pending) {
      for (const edge of edges) {
        if (edge[direction] !== current) continue;
        const next = direction === "provider" ? edge.consumer : edge.provider;
        chainEdges.add(edge);
        if (visited.has(next)) continue;

        visited.add(next);
        nodes.add(next);
        pending.push(next);
      }
    }
  }
  return { nodes, edges: chainEdges };
}
