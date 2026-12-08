import { fromJson } from "@bufbuild/protobuf";
import { PluginStatusSchema } from "@qisheng/proto/system/v1/plugins_pb";
import type { PluginStatusJson } from "@qisheng/proto/system/v1/plugins_pb";
import { describe, expect, it } from "vitest";
import {
  calculatePluginTopology,
  findPluginDependencyChain,
} from "./plugin-topology.rules";

const plugins: PluginStatusJson[] = [
  {
    id: "consumer",
    dependencies: [
      { serviceName: "service", providerPluginIds: ["provider"] },
      { serviceName: "extra", optional: true, providerPluginIds: ["helper"] },
    ],
  },
  {
    id: "provider",
    dependencies: [
      { serviceName: "platform", providerPluginIds: ["kernel"] },
      {
        serviceName: "hook",
        extensionPoint: true,
        providerPluginIds: ["consumer"],
      },
    ],
  },
  { id: "helper" },
  {
    id: "sibling",
    dependencies: [{ serviceName: "platform", providerPluginIds: ["kernel"] }],
  },
  { id: "isolated" },
];

describe("插件依赖关系图", () => {
  const topology = () =>
    calculatePluginTopology(
      plugins.map((plugin) => fromJson(PluginStatusSchema, plugin)),
    );

  it("按普通服务依赖分层，保留形成回路的扩展点提供关系", () => {
    const { layers, edges } = topology();
    expect(layers).toEqual([
      ["kernel", "helper", "isolated"],
      ["provider", "sibling"],
      ["consumer"],
    ]);
    expect(edges).toEqual(
      expect.arrayContaining([
        {
          provider: "kernel",
          consumer: "provider",
          kind: "required",
          services: ["platform"],
        },
        {
          provider: "helper",
          consumer: "consumer",
          kind: "optional",
          services: ["extra"],
        },
        {
          provider: "consumer",
          consumer: "provider",
          kind: "extension",
          services: ["hook"],
        },
      ]),
    );
  });

  it("经过扩展点回路遍历完整上下游，避开仅共享上游的同级节点", () => {
    const { edges } = topology();
    const highlights = findPluginDependencyChain(edges, "provider");
    expect([...highlights.nodes].sort()).toEqual([
      "consumer",
      "helper",
      "kernel",
      "provider",
    ]);
    expect(
      [...highlights.edges]
        .map(({ provider, consumer }) => `${provider}:${consumer}`)
        .sort(),
    ).toEqual([
      "consumer:provider",
      "helper:consumer",
      "kernel:provider",
      "provider:consumer",
    ]);
  });
});
