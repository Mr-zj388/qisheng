package kernel

import (
	"context"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
)

func (h *pluginHost) WithRequester(ctx context.Context, requester *commonv1.Requester) context.Context {
	if !h.canSetRequester {
		h.logger.WarnContext(ctx, "插件未声明设定请求者权限")
		return ctx
	}
	if !isValidRequester(requester) {
		h.logger.WarnContext(ctx, "忽略无效的请求者")
		return ctx
	}
	return h.services.identity.WithRequester(ctx, requester)
}

func isValidRequester(requester *commonv1.Requester) bool {
	client := requester.GetClient()
	tokenID := requester.GetAccessTokenId()
	if requester.GetKind() == commonv1.RequesterKind_REQUESTER_KIND_SYSTEM {
		return client == commonv1.ClientKind_CLIENT_KIND_UNSPECIFIED && tokenID == ""
	}
	switch client {
	case commonv1.ClientKind_CLIENT_KIND_DESKTOP, commonv1.ClientKind_CLIENT_KIND_BROWSER,
		commonv1.ClientKind_CLIENT_KIND_CLI, commonv1.ClientKind_CLIENT_KIND_MCP:
	default:
		return false
	}
	switch requester.GetKind() {
	case commonv1.RequesterKind_REQUESTER_KIND_USER:
		return tokenID == ""
	case commonv1.RequesterKind_REQUESTER_KIND_ACCESS_TOKEN:
		return tokenID != ""
	default:
		return false
	}
}
