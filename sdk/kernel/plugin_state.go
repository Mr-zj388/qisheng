package kernel

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
)

func (k *lifecycle) loadPluginState(dataDir string) error {
	k.enabled = make(map[string]bool)
	if dataDir == "" {
		return nil
	}
	k.statePath = filepath.Join(dataDir, "state", "plugins.json")
	data, err := os.ReadFile(k.statePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取插件启停状态 %q: %w", k.statePath, err)
	}
	var saved map[string]*bool
	if err := json.Unmarshal(data, &saved); err != nil {
		return fmt.Errorf("解析插件启停状态 %q: %w", k.statePath, err)
	}
	if saved == nil {
		return fmt.Errorf("插件启停状态 %q 必须是 JSON 对象", k.statePath)
	}
	for id, enabled := range saved {
		if enabled == nil {
			return fmt.Errorf("插件启停状态 %q 中插件 %q 的状态必须是布尔值", k.statePath, id)
		}
		if p := k.byID[id]; p != nil && p.isProtected() && !*enabled {
			k.logger.Warn("忽略受保护插件的历史停用状态", "plugin_id", id)
			continue
		}
		k.enabled[id] = *enabled
	}
	return nil
}

func (k *lifecycle) storePluginEnabled(id string, enabled bool) error {
	if k.statePath == "" {
		return fmt.Errorf("数据目录未配置，无法保存插件启停状态")
	}
	next := maps.Clone(k.enabled)
	next[id] = enabled
	if err := writePluginState(k.statePath, next); err != nil {
		return fmt.Errorf("保存插件启停状态 %q: %w", k.statePath, err)
	}
	k.enabled = next
	return nil
}

func writePluginState(path string, enabled map[string]bool) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, "plugins-*.json.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	err = json.NewEncoder(file).Encode(enabled)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return replacePluginState(file.Name(), path)
}
