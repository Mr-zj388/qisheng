package conversations

import (
	"context"
	"embed"
	"fmt"
	"math"
	"path/filepath"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/frontend"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	desktopv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/desktop/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	projectsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/projects/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	blob "github.com/Mr-zj388/qisheng/sdk/storage"
	"github.com/google/jsonschema-go/jsonschema"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

//go:embed migrations
var migrations embed.FS

//go:embed all:site
var site embed.FS

type plugin struct{ version string }

const defaultRunTimeout = 30 * time.Minute

const defaultMaxSteps = 25

type config struct {
	MaxSteps     int32 `json:"maxSteps,omitempty" jsonschema:"每次运行的模型步数额度，默认 25"`
	RunTimeoutMS int32 `json:"runTimeoutMs,omitempty" jsonschema:"单次运行的最长时间（毫秒），省略时为 1800000"`
}

var configSchema = func() *structpb.Struct {
	schema, err := jsonschema.For[config](nil)
	if err != nil {
		panic(err)
	}
	schema.Properties["maxSteps"].Minimum = new(float64(1))
	schema.Properties["maxSteps"].Maximum = new(float64(math.MaxInt32))
	schema.Properties["runTimeoutMs"].Minimum = new(float64(1))
	schema.Properties["runTimeoutMs"].Maximum = new(float64(math.MaxInt32))
	result, err := sdk.ConfigSchema(schema)
	if err != nil {
		panic(err)
	}
	return result
}()

// New 创建会话和页面插件。
func New(version string) sdk.Plugin { return &plugin{version} }

func (p *plugin) Manifest() *kernelv1.Manifest {
	const id = "conversations"
	return &kernelv1.Manifest{
		Id: id, Version: p.version, DisplayName: "会话", Description: "记录会话并在后台推进运行",
		Http:         &kernelv1.HTTPManifest{Enabled: true, ControlTokenPathPrefixes: []string{controlPrefix}},
		ConfigSchema: proto.CloneOf(configSchema),
		Web: &kernelv1.WebManifest{
			Entry: frontend.Entry(id, site),
			Pages: []*kernelv1.WebPage{
				{Route: "/conversations", ExportName: "ConversationPage"},
				{Route: "/conversations/:conversationId", ExportName: "ConversationPage"},
			},
			Navigation: []*kernelv1.WebNavigationItem{{Route: "/conversations", Label: "会话"}},
		},
		Provides: []*kernelv1.ServiceProvision{{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName}},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: toolsv1.ToolService_ServiceDesc.ServiceName}, {ServiceName: toolsv1.ApprovalRuleService_ServiceDesc.ServiceName},
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
			{ServiceName: agentsv1.AgentService_ServiceDesc.ServiceName},
			{ServiceName: modelsv1.ModelService_ServiceDesc.ServiceName},
			{ServiceName: projectsv1.ProjectService_ServiceDesc.ServiceName},
			{ServiceName: desktopv1.DialogService_ServiceDesc.ServiceName, Optional: true},
		},
	}
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	var settings config
	if err := host.Config(&settings); err != nil {
		return fmt.Errorf("读取会话配置: %w", err)
	}
	runTimeout := defaultRunTimeout
	if settings.RunTimeoutMS != 0 {
		runTimeout = time.Duration(settings.RunTimeoutMS) * time.Millisecond
	}
	storage, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得会话存储服务: %w", err)
	}
	paths, err := storagev1.NewStorageServiceClient(storage).GetPaths(ctx, &storagev1.GetPathsRequest{})
	if err != nil {
		return fmt.Errorf("获取会话存储目录: %w", err)
	}
	agents, err := host.Dependency(agentsv1.AgentService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得智能体服务: %w", err)
	}
	models, err := host.Dependency(modelsv1.ModelService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得会话模型服务: %w", err)
	}
	projects, err := host.Dependency(projectsv1.ProjectService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得项目服务: %w", err)
	}
	dialogs, err := host.Dependency(desktopv1.DialogService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得桌面对话框服务: %w", err)
	}
	db, err := sqlite.Open(ctx, host, migrations)
	if err != nil {
		return fmt.Errorf("打开会话索引: %w", err)
	}
	tools, err := host.Dependency(toolsv1.ToolService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	rules, err := host.Dependency(toolsv1.ApprovalRuleService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	if settings.MaxSteps == 0 {
		settings.MaxSteps = defaultMaxSteps
	}
	s := &service{
		maxSteps: settings.MaxSteps, tools: toolsv1.NewToolServiceClient(tools), rules: toolsv1.NewApprovalRuleServiceClient(rules), storage: blob.NewClient(storagev1.NewStorageServiceClient(storage), host.Logger()),
		ctx: ctx, host: host, runTimeout: runTimeout, root: filepath.Join(paths.GetFilesDir(), "sessions"),
		archive: filepath.Join(paths.GetFilesDir(), "archived_sessions"), db: db, logger: host.Logger(),
		agents: agentsv1.NewAgentServiceClient(agents), models: modelsv1.NewModelServiceClient(models),
		projects: projectsv1.NewProjectServiceClient(projects),
		sessions: make(map[string]*session), writeRecord: appendRecord,
	}
	if err := s.loadSessions(ctx); err != nil {
		return err
	}
	host.Defer(s.stop)
	h := &handler{service: s, dialogs: desktopv1.NewDialogServiceClient(dialogs)}
	httpx.RegisterRouteProvider(host, h)
	return nil
}
