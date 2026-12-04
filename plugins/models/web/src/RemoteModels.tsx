import type { Model } from "@qisheng/proto/models/v1/models_pb";
import { useMutation, useQuery } from "@tanstack/react-query";
import {
  Alert,
  Button,
  Checkbox,
  Flex,
  Input,
  Modal,
  Pagination,
  Spin,
  Typography,
} from "antd";
import { useState } from "react";
import * as api from "./models.api";

const pageSize = 12;

export function RemoteModels({
  id,
  models,
  onClose,
  onSaved,
}: {
  id: string;
  models: Model[];
  onClose: () => void;
  onSaved: () => void;
}) {
  const [checked, setChecked] = useState<string[]>([]);
  const [manual, setManual] = useState("");
  const [filter, setFilter] = useState("");
  const [page, setPage] = useState(1);
  const remote = useQuery({
    queryKey: ["models", "remote", id],
    queryFn: ({ signal }) => api.listRemoteModels(id, signal),
    retry: false,
  });
  const save = useMutation({
    mutationFn: (ids: string[]) => api.createModels(id, ids),
    onSuccess: onSaved,
  });
  const existing = new Set(models.map((model) => model.ref?.modelId));
  const available = (remote.data?.items ?? []).filter(
    (model) =>
      model.ref &&
      !existing.has(model.ref.modelId) &&
      model.ref.modelId.toLowerCase().includes(filter.toLowerCase()),
  );
  const ids = [
    ...checked,
    ...manual
      .split(/\r?\n/)
      .map((id) => id.trim())
      .filter(Boolean),
  ];

  return (
    <Modal
      open
      title="添加模型"
      footer={null}
      onCancel={onClose}
      closable={!save.isPending}
      maskClosable={!save.isPending}
      keyboard={!save.isPending}
    >
      <Flex vertical gap="middle">
        {remote.isPending && <Spin aria-label="正在拉取模型" />}
        {remote.error && (
          <Alert
            type="error"
            title={remote.error.message}
            action={
              <Button onClick={() => void remote.refetch()}>重新拉取</Button>
            }
          />
        )}
        {remote.isSuccess && (
          <>
            <Input
              aria-label="筛选远端模型"
              placeholder="按模型 ID 筛选"
              value={filter}
              onChange={(event) => {
                setFilter(event.target.value);
                setPage(1);
              }}
            />
            {available.length === 0 && (
              <Typography.Text type="secondary">
                没有匹配的可添加模型。
              </Typography.Text>
            )}
            <Checkbox.Group
              value={checked}
              style={{ display: "flex", flexDirection: "column", gap: 8 }}
            >
              {available
                .slice((page - 1) * pageSize, page * pageSize)
                .map((model) => {
                  const modelID = model.ref?.modelId ?? "";
                  return (
                    <Checkbox
                      key={modelID}
                      value={modelID}
                      onChange={(event) =>
                        setChecked((current) =>
                          event.target.checked
                            ? [...current, modelID]
                            : current.filter((id) => id !== modelID),
                        )
                      }
                    >
                      {modelID}
                      {model.needsCapabilityConfirmation
                        ? "（能力待确认）"
                        : ""}
                    </Checkbox>
                  );
                })}
            </Checkbox.Group>
            {available.length > pageSize && (
              <Pagination
                current={page}
                pageSize={pageSize}
                total={available.length}
                onChange={setPage}
                showSizeChanger={false}
                size="small"
              />
            )}
          </>
        )}
        <label>
          手动填写模型 ID（每行一个）
          <Input.TextArea
            value={manual}
            onChange={(event) => setManual(event.target.value)}
            rows={2}
          />
        </label>
        {save.error && <Alert type="error" title={save.error.message} />}
        <Flex gap="small">
          <Button
            type="primary"
            loading={save.isPending}
            disabled={ids.length === 0}
            onClick={() => save.mutate(ids)}
          >
            添加所选模型{ids.length ? "（" + ids.length + "）" : ""}
          </Button>
          <Button
            autoInsertSpace={false}
            disabled={save.isPending}
            onClick={onClose}
          >
            取消
          </Button>
        </Flex>
      </Flex>
    </Modal>
  );
}
