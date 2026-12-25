package tools

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Mr-zj388/qisheng/plugins/tools/internal/arguments"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"google.golang.org/protobuf/proto"
)

const (
	mcpPrefix   = "mcp__"
	maxToolName = 64
)

var staticName = regexp.MustCompile("^[a-z][a-z0-9]*(_[a-z0-9]+)+$")

type registeredTool struct {
	definition     *toolsv1.ToolDefinition
	definitionHash string
	originalName   string
	schema         *jsonschema.Schema
	client         toolsv1.ToolProviderClient
}

// 按当前可用的提供方构建目录，停用、重启和 MCP 同步后不沿用旧连接或旧风险。
func (h *handler) catalog(ctx context.Context) (map[string]registeredTool, error) {
	providers, err := h.host.Providers(toolsv1.ToolProvider_ServiceDesc.ServiceName)
	if err != nil {
		return nil, fmt.Errorf("取得工具提供方: %w", err)
	}
	catalog := make(map[string]registeredTool)
	var external []registeredTool
	for _, provider := range providers {
		manifest, err := h.plugins.GetPluginManifest(ctx, &kernelv1.GetPluginManifestRequest{PluginId: provider.PluginID})
		if err != nil {
			if provider.PluginID == "mcp" && ctx.Err() == nil {
				h.host.Logger().WarnContext(ctx, "读取 MCP 插件清单失败，跳过外部工具")
				continue
			}
			return nil, fmt.Errorf("读取插件 %q 的清单: %w", provider.PluginID, err)
		}
		names, err := declaredNames(manifest.GetManifest())
		if err != nil {
			return nil, err
		}
		client := toolsv1.NewToolProviderClient(provider.Conn)
		response, err := client.Describe(ctx, &toolsv1.DescribeRequest{})
		if err != nil {
			if provider.PluginID == "mcp" && ctx.Err() == nil {
				h.host.Logger().WarnContext(ctx, "读取 MCP 工具目录失败，跳过外部工具")
				continue
			}
			return nil, fmt.Errorf("读取插件 %q 的工具目录: %w", provider.PluginID, err)
		}
		for _, d := range response.GetTools() {
			tool, err := resolveTool(provider.PluginID, d, client)
			if provider.PluginID == "mcp" {
				if err != nil || d.GetDestinationParameter() != "" || strings.TrimSpace(d.GetMcpServerId()) == "" ||
					strings.TrimSpace(d.GetMcpServerName()) == "" || strings.TrimSpace(d.GetName()) == "" {
					h.host.Logger().WarnContext(ctx, "跳过定义或输入结构无效的外部工具", "server_id", d.GetMcpServerId(), "name", d.GetName())
					continue
				}
				external = append(external, tool)
				continue
			}
			if err != nil {
				return nil, err
			}
			if d.GetMcpServerId() != "" || d.GetMcpServerName() != "" {
				return nil, errDeclaration
			}
			if !names[d.GetName()] {
				return nil, errUndeclared
			}
			if _, exists := catalog[d.GetName()]; exists {
				return nil, errConflict
			}
			catalog[d.GetName()] = tool
		}
	}
	h.registerExternal(ctx, catalog, external)
	return catalog, nil
}

func resolveTool(id string, d *toolsv1.ToolDefinition, client toolsv1.ToolProviderClient) (registeredTool, error) {
	if d.GetInputSchema() == nil {
		return registeredTool{}, errDeclaration
	}
	resolved, err := arguments.Compile(d.GetInputSchema().AsMap())
	if err != nil {
		return registeredTool{}, errDeclaration
	}
	tool := registeredTool{definition: d, originalName: d.GetName(), client: client, schema: resolved}
	d.ProviderId = id
	if d.GetRiskLevel() == 0 && id == "mcp" {
		d.RiskLevel = dangerous
	}
	if d.GetRiskLevel() < readOnly || d.GetRiskLevel() > dangerous {
		return registeredTool{}, errDeclaration
	}
	if d.GetDestinationParameter() != "" && d.GetRiskLevel() != readOnly {
		return registeredTool{}, errDeclaration
	}
	d.ConcurrencySafe = d.GetConcurrencySafe() && d.GetRiskLevel() == readOnly
	if id == "mcp" {
		// 使用原名及规范化后的完整定义。确定性编码使 Schema 对象的键顺序不影响审批。
		encoded, err := (proto.MarshalOptions{Deterministic: true}).Marshal(d)
		if err != nil {
			return registeredTool{}, errDeclaration
		}
		tool.definitionHash = fmt.Sprintf("%x", sha256.Sum256(encoded))
	}
	return tool, nil
}

func declaredNames(manifest *kernelv1.Manifest) (map[string]bool, error) {
	for _, entry := range manifest.GetProvides() {
		if entry.GetServiceName() != toolsv1.ToolProvider_ServiceDesc.ServiceName {
			continue
		}
		fields := entry.GetDeclaration().GetFields()
		if len(fields) != 1 {
			return nil, errDeclaration
		}
		if manifest.GetId() == "mcp" {
			if fields["prefix"].GetStringValue() != mcpPrefix {
				return nil, errDeclaration
			}
			return nil, nil
		}
		names := make(map[string]bool)
		for _, item := range fields["toolNames"].GetListValue().GetValues() {
			name := item.GetStringValue()
			if names[name] || name == "current_time" && manifest.GetId() != "tools" {
				return nil, errConflict
			}
			if len(name) > maxToolName || !staticName.MatchString(name) ||
				(name != "current_time" && !strings.HasPrefix(name, manifest.GetId()+"_")) {
				return nil, errDeclaration
			}
			names[name] = true
		}
		if len(names) == 0 {
			return nil, errDeclaration
		}
		return names, nil
	}
	return nil, errDeclaration
}

var unsafeNameChar = regexp.MustCompile("[^a-zA-Z0-9_]")

// 先固定遍历顺序。同名服务、规范化重名及超长名称均以原始身份消歧。
func (h *handler) registerExternal(ctx context.Context, catalog map[string]registeredTool, tools []registeredTool) {
	slices.SortFunc(tools, func(a, b registeredTool) int {
		return cmp.Or(strings.Compare(a.definition.GetMcpServerId(), b.definition.GetMcpServerId()), strings.Compare(a.originalName, b.originalName))
	})
	seen := make(map[[2]string]bool)
	for _, tool := range tools {
		d := tool.definition
		key := [2]string{d.GetMcpServerId(), tool.originalName}
		if _, reserved := catalog[tool.originalName]; reserved || seen[key] || strings.HasPrefix(tool.originalName, mcpPrefix) {
			h.host.Logger().WarnContext(ctx, "跳过重名或占用保留名的外部工具", "server_id", d.GetMcpServerId())
			continue
		}
		seen[key] = true
		server := unsafeNameChar.ReplaceAllString(d.GetMcpServerName(), "_")
		normalized := unsafeNameChar.ReplaceAllString(tool.originalName, "_")
		name := mcpPrefix + server + "__" + normalized
		if _, exists := catalog[name]; exists || len(name) > maxToolName {
			hash := sha256.Sum256([]byte(fmt.Sprintf("%q", key)))
			suffix := fmt.Sprintf("_%x", hash[:6])
			// 两段都过长时平分可用长度，始终保留服务和工具两段。
			budget := maxToolName - len(mcpPrefix) - len("__") - len(suffix)
			server = server[:min(len(server), max(budget/2, budget-len(normalized)))]
			normalized = normalized[:min(len(normalized), budget-len(server))]
			name = mcpPrefix + server + "__" + normalized + suffix
		}
		if _, exists := catalog[name]; exists {
			h.host.Logger().WarnContext(ctx, "跳过短哈希仍冲突的外部工具", "name", name)
			continue
		}
		d.Name = name
		catalog[name] = tool
	}
}
