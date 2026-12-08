package kernel

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"github.com/google/jsonschema-go/jsonschema"
	"go.yaml.in/yaml/v4"
)

func (k *lifecycle) configure(byID map[string]*pluginInstance, options Options) error {
	for _, id := range slices.Sorted(maps.Keys(options.UserConfig)) {
		if byID[id] == nil {
			k.logger.Warn("忽略当前组合未启用插件的用户配置", "plugin_id", id)
		}
	}
	for _, plugin := range k.plugins {
		id := plugin.manifest.GetId()
		profileEnabled, hasProfile := options.ProfileEnabled[id]
		userEnabled, hasUser := options.UserEnabled[id]
		if plugin.isProtected() && ((hasProfile && !profileEnabled) || (hasUser && !userEnabled)) {
			return fmt.Errorf("配置 plugins.%s.enabled: 受保护插件不能停用", id)
		}
		enabled := !hasProfile || profileEnabled
		if hasUser {
			enabled = userEnabled
		}
		if saved, ok := k.enabled[id]; ok {
			enabled = saved
		}
		if enabled {
			k.transition(plugin, kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES, "等待必需依赖就绪")
		} else {
			k.transition(plugin, kernelv1.PluginState_PLUGIN_STATE_DISABLED, "启停状态配置为停用")
		}
		config, err := plugin.validateConfig(options.ProfileConfig[id], options.UserConfig[id])
		if err == nil {
			plugin.config = config
			continue
		}
		err = fmt.Errorf("配置 plugins.%s: %w", id, err)
		if enabled {
			k.transition(plugin, kernelv1.PluginState_PLUGIN_STATE_FAILED, err.Error())
		}
		k.logger.Error("插件配置校验失败", "plugin_id", id, "reason", err.Error())
		// 配置是本次运行的快照，修正文件后重启程序才会重新校验。
		if plugin.critical {
			return &CriticalPluginStartError{PluginID: id, Err: err}
		}
	}
	return nil
}

func (p *pluginInstance) validateConfig(profile, override yaml.Node) (json.RawMessage, error) {
	var merged any = map[string]any{}
	if profile.Kind != 0 {
		if err := profile.Decode(&merged); err != nil {
			return nil, fmt.Errorf("解析组合配置: %w", err)
		}
	}
	if override.Kind != 0 {
		var value any
		if err := override.Decode(&value); err != nil {
			return nil, fmt.Errorf("解析用户配置: %w", err)
		}
		merged = mergeConfig(merged, value)
	}
	data, err := json.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("配置必须能表示为 JSON: %w", err)
	}
	schema := jsonschema.Schema{Type: "object", AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}}}
	if declared := p.manifest.GetConfigSchema(); declared != nil {
		raw, err := declared.MarshalJSON()
		if err != nil {
			return nil, fmt.Errorf("编码清单配置结构: %w", err)
		}
		schema = jsonschema.Schema{}
		if err := json.Unmarshal(raw, &schema); err != nil {
			return nil, fmt.Errorf("解析清单配置结构: %w", err)
		}
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return nil, fmt.Errorf("解析清单配置结构引用: %w", err)
	}
	if err := resolved.Validate(merged); err != nil {
		return nil, err
	}
	return data, nil
}

func mergeConfig(base, override any) any {
	dst, baseObject := base.(map[string]any)
	src, overrideObject := override.(map[string]any)
	if !baseObject || !overrideObject {
		return override
	}
	for key, value := range src {
		dst[key] = mergeConfig(dst[key], value)
	}
	return dst
}
