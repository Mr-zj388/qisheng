package tools

import (
	"crypto/sha256"
	"fmt"
	"slices"

	"github.com/Mr-zj388/qisheng/plugins/tools/internal/arguments"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
)

const (
	readOnly        = toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY
	write           = toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_WRITE
	dangerous       = toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_DANGEROUS
	request         = commonv1.ApprovalMode_APPROVAL_MODE_REQUEST
	assisted        = commonv1.ApprovalMode_APPROVAL_MODE_ASSISTED
	fullAccess      = commonv1.ApprovalMode_APPROVAL_MODE_FULL_ACCESS
	allow           = toolsv1.ApprovalDecision_APPROVAL_DECISION_ALLOW
	requireApproval = toolsv1.ApprovalDecision_APPROVAL_DECISION_REQUIRE_APPROVAL
	deny            = toolsv1.ApprovalDecision_APPROVAL_DECISION_DENY
)

type approvalPolicy struct {
	mode        commonv1.ApprovalMode
	interactive bool
	tools       map[string]registeredTool
	known       map[string]bool
	rules       map[ruleKey]bool
}

func (p *approvalPolicy) evaluate(call *toolsv1.ToolCall) *toolsv1.ToolEvaluation {
	e := &toolsv1.ToolEvaluation{CallId: call.GetCallId(), Decision: allow}
	tool, ok := p.tools[call.GetName()]
	if !ok {
		e.Decision = deny
		e.ErrorCode = "TOOL_NOT_FOUND"
		e.Reason = "找不到工具"
		return e
	}
	d := tool.definition
	e.ToolSource = tool.source()
	e.McpServerId = d.GetMcpServerId()
	e.RiskLevel = d.GetRiskLevel()
	e.ConcurrencySafe = d.GetConcurrencySafe()
	args, err := arguments.Decode(call.GetRawArguments())
	if err != nil {
		e.Decision, e.ErrorCode, e.Reason = deny, "TOOL_ARGUMENTS_INVALID", "工具参数必须是合法的 JSON 对象"
		return e
	}
	if tool.schema.Validate(args) != nil {
		e.Decision, e.ErrorCode, e.Reason = deny, "TOOL_ARGUMENTS_INVALID", "参数不符合工具输入结构，请检查必填字段、类型与取值"
		return e
	}
	if parameter := d.GetDestinationParameter(); parameter != "" {
		raw, _ := args[parameter].(string)
		if !p.checkDestination(call, e, raw) {
			return e
		}
	}
	// 带一次批准重入的 MCP 调用先核验当前定义。改为只读或命中放行规则也不能沿用旧批准。
	if d.GetMcpServerId() != "" && len(call.GetApprovedFingerprints()) > 0 {
		p.require(call, e, "")
		if e.Decision == requireApproval {
			e.Reason = "MCP 工具调用或定义已变化，请重新批准"
		}
		return e
	}
	if p.rules[tool.ruleKey()] || p.rules[ruleKey{serverRule, d.GetMcpServerId()}] {
		return e
	}
	if e.RiskLevel == dangerous && p.mode != fullAccess || e.RiskLevel == write && p.mode == request {
		p.require(call, e, "")
	}
	return e
}

func (p *approvalPolicy) require(call *toolsv1.ToolCall, e *toolsv1.ToolEvaluation, destination string) {
	reason := "工具操作需要批准"
	if destination != "" {
		reason = "访问未知目的地需要批准"
	}
	if !p.interactive {
		e.Decision = deny
		e.Reason = reason + "，无人值守时已拒绝"
		return
	}
	tool := p.tools[call.GetName()]
	fields := []string{
		call.GetCallId(), call.GetName(), call.GetRawArguments(),
		tool.definition.GetProviderId(), e.GetMcpServerId(), tool.originalName, e.GetRiskLevel().String(), destination,
	}
	if tool.definitionHash != "" {
		fields = append(fields, tool.definitionHash)
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q", fields))))
	if slices.Contains(call.GetApprovedFingerprints(), fingerprint) {
		return
	}
	e.Decision = requireApproval
	e.ApprovalFingerprint = fingerprint
	e.Reason = reason
}
