// Package arguments 负责工具参数的严格 JSON 解码与输入结构编译。
package arguments

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"math/big"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Compile 只允许单份工具定义内的引用，不加载本机文件或网络资源。
func Compile(input map[string]any) (*jsonschema.Schema, error) {
	const location = "urn:qisheng:tool-input"
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(jsonschema.SchemeURLLoader{})
	if err := compiler.AddResource(location, input); err != nil {
		return nil, err
	}
	return compiler.Compile(location)
}

// v2 默认把 any 中的数值转换为 float64。保留原始字面量供校验器用有理数比较，
// 超出 big.Rat 可表示范围的指数直接拒绝，避免约束判断失真。
var exactNumbers = jsonv2.WithUnmarshalers(jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, dest *any) error {
	if dec.PeekKind() != jsontext.KindNumber {
		return errors.ErrUnsupported
	}
	token, err := dec.ReadToken()
	if err != nil {
		return err
	}
	raw := token.String()
	if _, ok := new(big.Rat).SetString(raw); !ok {
		return errors.New("工具参数数值超出可校验范围")
	}
	*dest = json.Number(raw)
	return nil
}))

// Decode 要求单个 JSON 对象，拒绝重复字段与尾随内容。
func Decode(raw string) (map[string]any, error) {
	var args map[string]any
	if err := jsonv2.Unmarshal([]byte(raw), &args, exactNumbers); err != nil {
		return nil, err
	}
	if args == nil {
		return nil, errors.New("工具参数必须是 JSON 对象")
	}
	return args, nil
}
