package tools

import (
	"net/url"
	"strings"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
)

// 各模式对未知目的地的豁免。已知 URL 和精确域名规则独立于风险档位。
var allowUnknown = map[commonv1.ApprovalMode]struct{ interactive, unattended bool }{
	request:    {false, false},
	assisted:   {false, false},
	fullAccess: {true, true},
}

// 初始目的地与跨主机重定向同走此判定。拒绝路径不传递包含 URL 的解析错误。
func (p *approvalPolicy) checkDestination(call *toolsv1.ToolCall, e *toolsv1.ToolEvaluation, raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		e.Decision, e.ErrorCode, e.Reason = deny, "TOOL_ARGUMENTS_INVALID", "目的地必须是有效的 HTTP 或 HTTPS 网址"
		return false
	}
	e.DestinationOrigin = parsed.Scheme + "://" + parsed.Host
	target, _, _ := strings.Cut(raw, "#")
	policy := allowUnknown[p.mode]
	exempt := p.interactive && policy.interactive || !p.interactive && policy.unattended
	if exempt || p.known[target] || p.rules[ruleKey{domainRule, canonicalHost(parsed.Hostname())}] {
		return true
	}
	p.require(call, e, target)
	return false
}
