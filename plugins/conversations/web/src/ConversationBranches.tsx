import type { BranchNavigation } from "@qisheng/proto/conversations/v1/conversations_pb";
import { Button, Flex, Input, Typography } from "antd";
import { useState } from "react";

export function ConversationBranches({
  branches,
  disabled,
  onSwitch,
}: {
  branches?: BranchNavigation;
  disabled: boolean;
  onSwitch: (leafEventId: string) => void;
}) {
  if (!branches || branches.total < 2) return null;
  return (
    <Flex gap="small" align="center" role="group" aria-label="会话分支">
      <Button
        size="small"
        disabled={disabled || !branches.previousLeafEventId}
        onClick={() => onSwitch(branches.previousLeafEventId)}
      >
        上一分支
      </Button>
      <Typography.Text aria-live="polite">
        {branches.position}/{branches.total}
      </Typography.Text>
      <Button
        size="small"
        disabled={disabled || !branches.nextLeafEventId}
        onClick={() => onSwitch(branches.nextLeafEventId)}
      >
        下一分支
      </Button>
    </Flex>
  );
}

export function EditQuestion({
  text,
  disabled,
  onEdit,
}: {
  text: string;
  disabled: boolean;
  onEdit: (text: string, onSuccess: () => void) => void;
}) {
  const [draft, setDraft] = useState<string>();
  if (draft === undefined) {
    return (
      <Button
        size="small"
        type="text"
        disabled={disabled}
        onClick={() => setDraft(text)}
      >
        编辑提问
      </Button>
    );
  }
  return (
    <form
      onSubmit={(event) => {
        event.preventDefault();
        if (!disabled && draft.trim()) onEdit(draft, () => setDraft(undefined));
      }}
    >
      <Flex vertical gap="small">
        <Input.TextArea
          aria-label="编辑提问"
          value={draft}
          rows={3}
          disabled={disabled}
          onChange={(event) => setDraft(event.target.value)}
        />
        <Flex gap="small" justify="end">
          <Button size="small" onClick={() => setDraft(undefined)}>
            取消
          </Button>
          <Button
            size="small"
            type="primary"
            htmlType="submit"
            disabled={disabled || !draft.trim()}
          >
            保存并生成
          </Button>
        </Flex>
      </Flex>
    </form>
  );
}

export function RegenerateAnswer({
  disabled,
  onRegenerate,
  label = "重新生成",
}: {
  disabled: boolean;
  onRegenerate: () => void;
  label?: string;
}) {
  return (
    <Button size="small" type="text" disabled={disabled} onClick={onRegenerate}>
      {label}
    </Button>
  );
}
