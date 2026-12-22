import { ApprovalMode } from "@qisheng/proto/common/v1/approval_pb";
import {
  ApprovalRuleScope,
  ToolRiskLevel,
} from "@qisheng/proto/tools/v1/tools_pb";
import { useQueryClient, useQuery, useMutation } from "@tanstack/react-query";
import { Alert, Button, Flex, Radio, Spin, Tag, Typography } from "antd";
import {
  deleteApprovalRule,
  getDefaultApprovalMode,
  listApprovalRules,
  listTools,
  updateDefaultApprovalMode,
} from "./tools.api";

const modes = [
  {
    value: ApprovalMode.REQUEST,
    label: "请求批准",
    mode: "APPROVAL_MODE_REQUEST",
  },
  {
    value: ApprovalMode.ASSISTED,
    label: "帮我批准",
    mode: "APPROVAL_MODE_ASSISTED",
  },
  {
    value: ApprovalMode.FULL_ACCESS,
    label: "完全访问",
    mode: "APPROVAL_MODE_FULL_ACCESS",
  },
] as const;

const riskLabels = {
  [ToolRiskLevel.READ_ONLY]: "只读",
  [ToolRiskLevel.WRITE]: "会改动数据",
  [ToolRiskLevel.DANGEROUS]: "危险",
  [ToolRiskLevel.UNSPECIFIED]: "未分级",
};
const scopeLabels = {
  [ApprovalRuleScope.DOMAIN]: "域名",
  [ApprovalRuleScope.TOOL]: "工具",
  [ApprovalRuleScope.MCP_SERVER]: "MCP 服务",
  [ApprovalRuleScope.UNSPECIFIED]: "未知范围",
};

const settingsKey = ["tools", "settings"] as const;
const rulesKey = ["tools", "rules"] as const;

export function ToolSettings() {
  const client = useQueryClient();
  const settings = useQuery({
    queryKey: settingsKey,
    queryFn: ({ signal }) => getDefaultApprovalMode(signal),
  });
  const rules = useQuery({
    queryKey: rulesKey,
    queryFn: ({ signal }) => listApprovalRules(signal),
  });
  const tools = useQuery({
    queryKey: ["tools", "catalog"],
    queryFn: ({ signal }) => listTools(signal),
  });
  const save = useMutation({
    mutationFn: updateDefaultApprovalMode,
    onSuccess: () => client.invalidateQueries({ queryKey: settingsKey }),
  });
  const revoke = useMutation({
    mutationFn: deleteApprovalRule,
    onSuccess: () => client.invalidateQueries({ queryKey: rulesKey }),
  });
  const failure = [settings, rules, tools].find((query) => query.error);
  if (failure?.error) {
    return (
      <Alert
        type="error"
        showIcon
        title={failure.error.message}
        action={<Button onClick={() => void failure.refetch()}>重试</Button>}
      />
    );
  }
  if (!settings.data || !rules.data || !tools.data)
    return <Spin aria-label="加载工具与审批" />;
  const selected = save.isPending
    ? modes.find((option) => option.mode === save.variables.mode)?.value
    : settings.data.mode;
  return (
    <Flex vertical gap="middle">
      <Flex vertical gap="small">
        <Typography.Text strong>全局默认审批模式</Typography.Text>
        <Radio.Group
          aria-label="全局默认审批模式"
          value={selected}
          disabled={save.isPending}
          onChange={(event) => {
            const option = modes.find(
              (item) => item.value === event.target.value,
            );
            if (option) save.mutate({ mode: option.mode });
          }}
        >
          {modes.map(({ value, label }) => (
            <Radio key={value} value={value}>
              {label}
            </Radio>
          ))}
        </Radio.Group>
        {selected === ApprovalMode.FULL_ACCESS && (
          <Alert
            showIcon
            type="warning"
            title="完全访问会自动批准危险工具。交互会话和无人值守自动化都会直接放行未知网址。"
          />
        )}
        {save.error && (
          <Alert showIcon type="error" title={save.error.message} />
        )}
      </Flex>
      <Flex vertical gap="small">
        <Typography.Text strong>已注册工具</Typography.Text>
        {tools.data.tools.map((tool) => (
          <Flex key={tool.name} align="center" gap="small" wrap>
            <Typography.Text code>{tool.name}</Typography.Text>
            <Tag
              color={
                tool.riskLevel === ToolRiskLevel.DANGEROUS
                  ? "error"
                  : tool.riskLevel === ToolRiskLevel.WRITE
                    ? "warning"
                    : "default"
              }
            >
              {riskLabels[tool.riskLevel]}
            </Tag>
            <Typography.Text type="secondary">
              {tool.description}
            </Typography.Text>
          </Flex>
        ))}
      </Flex>
      <Flex vertical gap="small">
        <Typography.Text strong>放行规则</Typography.Text>
        {rules.data.rules.length === 0 && (
          <Typography.Text type="secondary">暂无放行规则</Typography.Text>
        )}
        {rules.data.rules.map((rule) => (
          <Flex
            key={rule.id}
            gap="small"
            align="center"
            justify="space-between"
            wrap
          >
            <Flex gap="small" align="center" wrap>
              <Tag>{scopeLabels[rule.scope]}</Tag>
              <Typography.Text>{rule.target}</Typography.Text>
            </Flex>
            <Button
              size="small"
              aria-label={"撤销 " + rule.target}
              loading={revoke.isPending && revoke.variables === rule.id}
              disabled={revoke.isPending}
              onClick={() => revoke.mutate(rule.id)}
            >
              撤销
            </Button>
          </Flex>
        ))}
        {revoke.error && (
          <Alert showIcon type="error" title={revoke.error.message} />
        )}
      </Flex>
    </Flex>
  );
}
