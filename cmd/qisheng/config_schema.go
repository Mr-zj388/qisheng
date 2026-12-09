package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/Mr-zj388/qisheng/profiles"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/spf13/cobra"
)

func newConfigSchemaCommand(builtins func(string) []sdk.Plugin) *cobra.Command {
	return &cobra.Command{
		Use:    "config-schema",
		Short:  "生成组合与用户配置的 JSON Schema",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// 生成只读取清单，无需实例的数据目录。
			return writeConfigSchema(cmd.OutOrStdout(), builtins(""))
		},
	}
}

func writeConfigSchema(out io.Writer, builtins []sdk.Plugin) error {
	deny := &jsonschema.Schema{Not: &jsonschema.Schema{}}
	userPlugins := &jsonschema.Schema{Type: "object", AdditionalProperties: deny, Properties: map[string]*jsonschema.Schema{}}
	profileEntry := &jsonschema.Schema{}
	profilePlugins := &jsonschema.Schema{Type: "array", MinItems: new(1), Items: profileEntry}
	root := &jsonschema.Schema{
		Schema:  "https://json-schema.org/draft/2020-12/schema",
		Comment: "由 task gen 生成。",
		Title:   "奇胜插件配置",
		Type:    "object",
		Properties: map[string]*jsonschema.Schema{
			"plugins": {OneOf: []*jsonschema.Schema{profilePlugins, userPlugins}},
		},
		Required:             []string{"plugins"},
		AdditionalProperties: deny,
		Defs:                 map[string]*jsonschema.Schema{},
	}
	for _, plugin := range builtins {
		manifest := plugin.Manifest()
		id := manifest.GetId()
		schema := &jsonschema.Schema{Type: "object", AdditionalProperties: deny}
		if declared := manifest.GetConfigSchema(); declared != nil {
			data, err := declared.MarshalJSON()
			if err != nil {
				return fmt.Errorf("编码插件 %s 的配置结构: %w", id, err)
			}
			schema = &jsonschema.Schema{}
			if err := json.Unmarshal(data, schema); err != nil {
				return fmt.Errorf("解析插件 %s 的配置结构: %w", id, err)
			}
			if _, err := schema.Resolve(nil); err != nil {
				return fmt.Errorf("解析插件 %s 的配置结构引用: %w", id, err)
			}
			// 保留独立资源的引用作用域，插件内部的片段引用仍从自己的结构根解析。
			if schema.ID == "" {
				schema.ID = "urn:qisheng:config:" + id
			}
			allowConfigOverlay(schema)
		}
		if schema.Properties == nil {
			schema.Properties = make(map[string]*jsonschema.Schema)
		}
		if id == "storage" {
			// dataDir 属于内核实例，由应用入口注入，配置文件不能覆盖。
			delete(schema.Properties, "dataDir")
		}
		mode := &jsonschema.Schema{Type: "string", Description: "插件运行方式，缺省进程内", Enum: []any{profiles.InProcess}}
		if profiles.SupportsOutOfProcess(id) {
			mode.Enum = append(mode.Enum, profiles.OutOfProcess)
		}
		schema.Properties["mode"] = mode
		schema.Properties["enabled"] = &jsonschema.Schema{Type: "boolean", Description: "插件启停默认值，缺省启用"}
		root.Defs[id] = schema
		ref := &jsonschema.Schema{Ref: "#/$defs/" + id}
		userPlugins.Properties[id] = ref
		profileEntry.OneOf = append(profileEntry.OneOf, &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"id":                   {Type: "string", Const: new(any(id)), Description: manifest.GetDisplayName()},
				"enabled":              {Type: "boolean", Description: "插件启停默认值，缺省启用"},
				"mode":                 mode,
				"critical":             {Type: "boolean"},
				"stopOnRuntimeFailure": {Type: "boolean", Description: "运行中故障或因必需依赖故障需要卸载时，关停整个内核"},
				"config": {Ref: ref.Ref, Not: &jsonschema.Schema{AnyOf: []*jsonschema.Schema{
					{Required: []string{"enabled"}}, {Required: []string{"mode"}},
				}}},
			},
			Required:             []string{"id"},
			AdditionalProperties: deny,
		})
	}
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(root); err != nil {
		return fmt.Errorf("写入配置结构: %w", err)
	}
	return nil
}

// 编辑器检查单层对象中的字段。合并后才能判断必填项是否缺失。
// 数组整段替换，数组元素仍使用原有结构。
func allowConfigOverlay(schema *jsonschema.Schema) {
	schema.Required = nil
	schema.MinProperties = nil
	schema.DependentRequired = nil
	schema.DependencyStrings = nil
	for _, fields := range []map[string]*jsonschema.Schema{schema.Properties, schema.PatternProperties} {
		for _, field := range fields {
			allowConfigOverlay(field)
		}
	}
	if schema.AdditionalProperties != nil {
		allowConfigOverlay(schema.AdditionalProperties)
	}
}
