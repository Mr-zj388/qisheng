package models

import (
	_ "embed"

	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

//go:embed catalog.json
var catalogJSON []byte

var catalog, presets = loadCatalog()

func loadCatalog() (*modelsv1.ListPresetsResponse, map[string]*modelsv1.ProviderPreset) {
	var catalog modelsv1.ListPresetsResponse
	if err := protojson.Unmarshal(catalogJSON, &catalog); err != nil {
		panic("内置厂商目录无效: " + err.Error())
	}
	presets := make(map[string]*modelsv1.ProviderPreset, len(catalog.GetItems()))
	for _, preset := range catalog.GetItems() {
		presets[preset.GetProvider().GetId()] = preset
	}
	return &catalog, presets
}
