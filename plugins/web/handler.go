package web

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	webv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/web/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

type handler struct {
	toolsv1.UnimplementedToolProviderServer
	host     sdk.Host
	client   *http.Client
	provider string
}

func (*handler) Describe(context.Context, *toolsv1.DescribeRequest) (*toolsv1.DescribeResponse, error) {
	schema := func(name string) *structpb.Struct {
		s, _ := structpb.NewStruct(map[string]any{
			"type": "object", "additionalProperties": false, "required": []any{name},
			"properties": map[string]any{name: map[string]any{"type": "string", "pattern": `\S`}},
		})
		return s
	}
	const readOnly = toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY
	return &toolsv1.DescribeResponse{Tools: []*toolsv1.ToolDefinition{
		{Name: searchName, Description: "搜索互联网，返回网页标题、网址和摘要", InputSchema: schema("query"), RiskLevel: readOnly, ConcurrencySafe: true},
		{Name: fetchName, Description: "读取 HTTP 或 HTTPS 网页的正文、纯文本、Markdown 或 JSON", InputSchema: schema("url"), RiskLevel: readOnly, ConcurrencySafe: true, DestinationParameter: "url"},
	}}, nil
}

func (h *handler) ExecuteTool(stream toolsv1.ToolProvider_ExecuteToolServer) error {
	if sdk.CallerID(stream.Context()) != "tools" {
		return status.Error(codes.PermissionDenied, "请通过工具服务调用")
	}
	req, err := stream.Recv()
	if err != nil {
		return fmt.Errorf("读取网页工具调用: %w", err)
	}
	start := req.GetStart()
	var args struct {
		URL   string `json:"url"`
		Query string `json:"query"`
	}
	if err := json.Unmarshal([]byte(start.GetRawArguments()), &args); err != nil {
		return status.Error(codes.InvalidArgument, "网页工具参数无效")
	}
	var text string
	switch start.GetName() {
	case fetchName:
		text, err = h.fetch(stream, args.URL)
	case searchName:
		text, err = h.search(stream.Context(), args.Query)
	default:
		return status.Error(codes.InvalidArgument, "网页工具名无效")
	}
	if err != nil {
		text = err.Error()
	}
	// 每帧都须是合法 UTF-8，且不能超过内核单条消息的 4 MiB 上限。
	const frameSize = 256 << 10
	for {
		n := min(frameSize, len(text))
		for n < len(text) && !utf8.RuneStart(text[n]) {
			n--
		}
		if sendErr := stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Text{Text: text[:n]}, IsError: err != nil}); sendErr != nil {
			return sendErr
		}
		if n == len(text) {
			return nil
		}
		text = text[n:]
	}
}

func (h *handler) search(ctx context.Context, query string) (string, error) {
	providers, err := h.host.Providers(webv1.WebSearchProvider_ServiceDesc.ServiceName)
	if err != nil {
		return "", fmt.Errorf("无法获取网页搜索提供方")
	}
	for _, p := range providers {
		if p.PluginID != h.provider {
			continue
		}
		result, err := webv1.NewWebSearchProviderClient(p.Conn).Search(ctx, &webv1.SearchRequest{Query: query})
		if err != nil {
			if e, ok := errs.FromGRPC(err); ok {
				return "", e
			}
			return "", fmt.Errorf("网页搜索失败，请检查提供方连接")
		}
		if len(result.GetResults()) == 0 {
			return result.GetRawText(), nil
		}
		var text strings.Builder
		for _, r := range result.GetResults() {
			fmt.Fprintf(&text, "%s\n%s\n%s\n\n", r.GetTitle(), r.GetUrl(), r.GetHighlights())
		}
		return strings.TrimSpace(text.String()), nil
	}
	return "", fmt.Errorf("网页搜索提供方 %s 不可用，请检查插件设置", h.provider)
}
