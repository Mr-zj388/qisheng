// Package arguments 负责工具参数的严格 JSON 解码与输入结构编译。
package arguments

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	maxNumberLength = 128
	maxAbsExponent  = 1000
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

// 解码器已校验 JSON 数字语法。先限制原文和指数，避免校验器展开巨大的有理数，
// 再以 json.Number 保留精度，避免 any 默认转换为 float64。
var exactNumbers = jsonv2.WithUnmarshalers(jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, dest *any) error {
	if dec.PeekKind() != jsontext.KindNumber {
		return errors.ErrUnsupported
	}
	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	if len(raw) > maxNumberLength {
		return errors.New("工具参数数字过长")
	}
	number := string(raw)
	if i := strings.IndexAny(number, "eE"); i >= 0 {
		exp, err := strconv.Atoi(number[i+1:])
		if err != nil || exp < -maxAbsExponent || exp > maxAbsExponent {
			return errors.New("工具参数数字的指数超出可校验范围")
		}
	}
	*dest = json.Number(number)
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
