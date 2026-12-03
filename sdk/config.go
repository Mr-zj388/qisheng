package sdk

import (
	"encoding/json"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

// ConfigSchema 将 JSON Schema 转换为清单字段。可用 jsonschema.For 从 Go 类型生成 schema。
func ConfigSchema(schema *jsonschema.Schema) (*structpb.Struct, error) {
	data, err := json.Marshal(schema)
	if err != nil {
		return nil, fmt.Errorf("编码配置结构: %w", err)
	}
	var result structpb.Struct
	if err := protojson.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("转换清单配置结构: %w", err)
	}
	return &result, nil
}
