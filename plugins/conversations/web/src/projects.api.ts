import {
  ListSidebarProjectsResponseSchema,
  PickProjectDirectoryResponseSchema,
  SidebarProjectResponseSchema,
  type CreateSidebarProjectRequestJson,
  type MoveSidebarProjectRequestJson,
  type RenameSidebarProjectRequestJson,
} from "@qisheng/proto/conversations/v1/projects_pb";
import { request } from "@qisheng/ui-sdk";

const path = "/api/conversations/projects";

export const projectListKey = ["conversations", "projects"];

export function listProjects(signal: AbortSignal) {
  return request(path, ListSidebarProjectsResponseSchema, { signal });
}

export function createProject(data: CreateSidebarProjectRequestJson) {
  return request(path, SidebarProjectResponseSchema, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(data),
  });
}

export function renameProject(
  id: string,
  data: RenameSidebarProjectRequestJson,
) {
  return request(
    path + "/" + encodeURIComponent(id),
    SidebarProjectResponseSchema,
    {
      method: "PATCH",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(data),
    },
  );
}

export function moveProject(id: string, data: MoveSidebarProjectRequestJson) {
  return request(path + "/" + encodeURIComponent(id) + "/move", null, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(data),
  });
}

export function removeProject(id: string) {
  return request(path + "/" + encodeURIComponent(id), null, {
    method: "DELETE",
  });
}

export function pickDirectory() {
  return request(path + "/pick-directory", PickProjectDirectoryResponseSchema, {
    method: "POST",
  });
}
