package tools

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/google/uuid"
	"golang.org/x/net/idna"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	domainRule = toolsv1.ApprovalRuleScope_APPROVAL_RULE_SCOPE_DOMAIN
	toolRule   = toolsv1.ApprovalRuleScope_APPROVAL_RULE_SCOPE_TOOL
	serverRule = toolsv1.ApprovalRuleScope_APPROVAL_RULE_SCOPE_MCP_SERVER
)

type ruleKey struct {
	scope    toolsv1.ApprovalRuleScope
	identity string
}

func (tool registeredTool) source() *toolsv1.ToolSource {
	return &toolsv1.ToolSource{
		ProviderId: tool.definition.GetProviderId(), McpServerId: tool.definition.GetMcpServerId(),
		OriginalName: tool.originalName,
	}
}

func (tool registeredTool) ruleKey() ruleKey {
	d := tool.definition
	return ruleKey{toolRule, fmt.Sprintf("%q", []string{d.GetProviderId(), d.GetMcpServerId(), tool.originalName})}
}

func canonicalHost(name string) string {
	if ip, err := netip.ParseAddr(name); err == nil {
		return ip.String()
	}
	host, err := idna.Lookup.ToASCII(name)
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if err != nil || host == "" || len(host) > 253 || strings.Contains(host, "..") || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return ""
	}
	return host
}

func (h *handler) GetDefaultApprovalMode(ctx context.Context, _ *toolsv1.GetDefaultApprovalModeRequest) (*toolsv1.GetDefaultApprovalModeResponse, error) {
	mode, err := h.findDefaultMode(ctx)
	if err != nil {
		return nil, err
	}
	return &toolsv1.GetDefaultApprovalModeResponse{Mode: mode}, nil
}

func (h *handler) CreateApprovalRule(ctx context.Context, req *toolsv1.CreateApprovalRuleRequest) (*toolsv1.CreateApprovalRuleResponse, error) {
	if sdk.Requester(ctx).GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER {
		return nil, errUserRequired
	}
	target := req.GetTarget()
	key := ruleKey{scope: req.GetScope()}
	switch req.GetScope() {
	case domainRule:
		target = canonicalHost(target)
		key.identity = target
	case toolRule, serverRule:
		catalog, err := h.catalog(ctx)
		if err != nil {
			return nil, err
		}
		if req.GetScope() == toolRule {
			if req.GetToolSource() == nil {
				return nil, errRuleInvalid
			}
			tool, ok := catalog[target]
			if !ok || !proto.Equal(tool.source(), req.GetToolSource()) {
				return nil, errRuleSourceChanged
			}
			key = tool.ruleKey()
		} else {
			for _, tool := range catalog {
				if tool.definition.GetMcpServerId() == target {
					key.identity = target
					break
				}
			}
		}
	}
	if key.identity == "" {
		return nil, errRuleInvalid
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("生成放行规则 ID: %w", err)
	}
	rule := &toolsv1.ApprovalRule{Scope: req.GetScope(), Target: target, Id: id.String(), CreatedAt: timestamppb.New(time.Now())}
	if err := h.insertApprovalRule(ctx, rule, key); err != nil {
		return nil, err
	}
	return &toolsv1.CreateApprovalRuleResponse{Rule: rule}, nil
}

func (h *handler) ListApprovalRules(ctx context.Context, _ *toolsv1.ListApprovalRulesRequest) (*toolsv1.ListApprovalRulesResponse, error) {
	if sdk.Requester(ctx).GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER {
		return nil, errUserRequired
	}
	rules, _, err := h.findApprovalRules(ctx)
	if err != nil {
		return nil, err
	}
	return &toolsv1.ListApprovalRulesResponse{Rules: rules}, nil
}

func (h *handler) DeleteApprovalRule(ctx context.Context, req *toolsv1.DeleteApprovalRuleRequest) (*toolsv1.DeleteApprovalRuleResponse, error) {
	if sdk.Requester(ctx).GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER {
		return nil, errUserRequired
	}
	if err := h.deleteApprovalRule(ctx, req.GetId()); err != nil {
		return nil, err
	}
	return &toolsv1.DeleteApprovalRuleResponse{}, nil
}
