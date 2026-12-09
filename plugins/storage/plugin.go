package storage

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/google/jsonschema-go/jsonschema"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

type plugin struct {
	version string
}

type config struct {
	DataDir string `json:"dataDir,omitempty" jsonschema:"存储根目录，由应用入口传入"`
}

var configSchema = func() *structpb.Struct {
	schema, err := jsonschema.For[config](nil)
	if err != nil {
		panic(err)
	}
	schema.Properties["dataDir"].MinLength = new(1)
	result, err := sdk.ConfigSchema(schema)
	if err != nil {
		panic(err)
	}
	return result
}()

// New 创建存储插件，在启动时通过宿主配置取得数据目录。
func New(version string) sdk.Plugin {
	return &plugin{version: version}
}

func (p *plugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:           "storage",
		Version:      p.version,
		DisplayName:  "存储",
		Description:  "分配插件专属的数据库路径和文件目录",
		Provides:     []*kernelv1.ServiceProvision{{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName}},
		ConfigSchema: proto.CloneOf(configSchema),
	}
}

func (p *plugin) Start(_ context.Context, host sdk.Host) error {
	var cfg config
	if err := host.Config(&cfg); err != nil {
		return err
	}
	root, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("解析存储的数据目录: %w", err)
	}
	storagev1.RegisterStorageServiceServer(host, &handler{pluginsDir: filepath.Join(root, "plugins")})
	return nil
}
