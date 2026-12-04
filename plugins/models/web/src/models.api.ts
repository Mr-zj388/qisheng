import {
  CreateProviderResponseSchema,
  GetDefaultModelResponseSchema,
  ListModelsResponseSchema,
  ListPresetsResponseSchema,
  ListProvidersResponseSchema,
  type CreateProviderRequestJson,
  type SetDefaultModelRequestJson,
  type UpdateModelRequestJson,
  type UpdateProviderRequestJson,
} from "@qisheng/proto/models/v1/models_pb";
import { TestConnectionResponseSchema } from "@qisheng/proto/models/v1/provider_pb";
import type { ModelRef } from "@qisheng/proto/common/v1/conversation_item_pb";
import { request } from "@qisheng/ui-sdk";

const path = "/api/models";
const providerPath = (id: string) =>
  path + "/providers/" + encodeURIComponent(id);
const modelPath = (ref: ModelRef) =>
  providerPath(ref.providerId) +
  "/models?" +
  new URLSearchParams({ modelId: ref.modelId });

function json(method: string, data: unknown) {
  return {
    method,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(data),
  };
}

export function listProviders(cursor: string, signal: AbortSignal) {
  return request(
    path + "/providers?cursor=" + encodeURIComponent(cursor),
    ListProvidersResponseSchema,
    { signal },
  );
}

export function listPresets(signal: AbortSignal) {
  return request(path + "/presets", ListPresetsResponseSchema, { signal });
}

export function getDefaultModel(signal: AbortSignal) {
  return request(path + "/default", GetDefaultModelResponseSchema, { signal });
}

export function createProvider(data: CreateProviderRequestJson) {
  return request(
    path + "/providers",
    CreateProviderResponseSchema,
    json("POST", data),
  );
}

export function updateProvider(id: string, data: UpdateProviderRequestJson) {
  return request(providerPath(id), null, json("PUT", data));
}

export function deleteProvider(id: string) {
  return request(providerPath(id), null, { method: "DELETE" });
}

export function listRemoteModels(id: string, signal: AbortSignal) {
  return request(
    providerPath(id) + "/remote-models",
    ListModelsResponseSchema,
    { method: "POST", signal },
  );
}

export function testConnection(id: string) {
  return request(
    providerPath(id) + "/test-connection",
    TestConnectionResponseSchema,
    { method: "POST" },
  );
}

export function createModels(id: string, modelIds: string[]) {
  return request(
    providerPath(id) + "/models",
    ListModelsResponseSchema,
    json("POST", { modelIds }),
  );
}

export function updateModel(ref: ModelRef, data: UpdateModelRequestJson) {
  return request(modelPath(ref), null, json("PUT", data));
}

export function deleteModel(ref: ModelRef) {
  return request(modelPath(ref), null, { method: "DELETE" });
}

export function setDefaultModel(ref: ModelRef) {
  const data: SetDefaultModelRequestJson = {
    ref: { providerId: ref.providerId, modelId: ref.modelId },
  };
  return request(path + "/default", null, json("PUT", data));
}
