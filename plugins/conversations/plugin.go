package conversations

import (
	"context"
	"embed"
	"fmt"
	"math"
	"path/filepath"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	"github.com/Mr-zj388/qisheng/sdk/frontend"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	desktopv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/desktop/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	projectsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/projects/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/Mr-zj388/qisheng/sdk/storage"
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

type config struct {
	RunTimeoutMS         int32 `json:"runTimeoutMs,omitempty" jsonschema:"单次运行的最长时间（毫秒），省略时为 1800000"`
	DraftAttachmentTTLMS int32 `json:"draftAttachmentTtlMs,omitempty" jsonschema:"未发送临时图片附件的保留时长（毫秒），省略时为 86400000"`
}

var configSchema = func() *structpb.Struct {
	schema, err := jsonschema.For[config](nil)
	if err != nil {
		panic(err)
	}
	schema.Properties["runTimeoutMs"].Minimum = new(float64(1))
	schema.Properties["runTimeoutMs"].Maximum = new(float64(math.MaxInt32))
	schema.Properties["draftAttachmentTtlMs"].Minimum = new(float64(1))
	schema.Properties["draftAttachmentTtlMs"].Maximum = new(float64(int32((7 * 24 * time.Hour) / time.Millisecond)))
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
		Http:         &kernelv1.HTTPManifest{Enabled: true},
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
	draftTTL := defaultDraftAttachmentTTL
	if settings.DraftAttachmentTTLMS != 0 {
		draftTTL = time.Duration(settings.DraftAttachmentTTLMS) * time.Millisecond
	}
	storageConn, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得会话存储服务: %w", err)
	}
	storageRPC := storagev1.NewStorageServiceClient(storageConn)
	paths, err := storageRPC.GetPaths(ctx, &storagev1.GetPathsRequest{})
	if err != nil {
		return fmt.Errorf("获取会话存储目录: %w", err)
	}
	files, err := filestore.Open(paths.GetFilesDir())
	if err != nil {
		return fmt.Errorf("打开会话附件目录: %w", err)
	}
	agents, err := host.Dependency(agentsv1.AgentService_ServiceDesc.ServiceName)
	if err != nil {
		_ = files.Close()
		return fmt.Errorf("取得智能体服务: %w", err)
	}
	models, err := host.Dependency(modelsv1.ModelService_ServiceDesc.ServiceName)
	if err != nil {
		_ = files.Close()
		return fmt.Errorf("取得会话模型服务: %w", err)
	}
	projects, err := host.Dependency(projectsv1.ProjectService_ServiceDesc.ServiceName)
	if err != nil {
		_ = files.Close()
		return fmt.Errorf("取得项目服务: %w", err)
	}
	dialogs, err := host.Dependency(desktopv1.DialogService_ServiceDesc.ServiceName)
	if err != nil {
		_ = files.Close()
		return fmt.Errorf("取得桌面对话框服务: %w", err)
	}
	db, err := sqlite.Open(ctx, host, migrations)
	if err != nil {
		_ = files.Close()
		return fmt.Errorf("打开会话索引: %w", err)
	}
	s := &service{
		ctx: ctx, host: host, runTimeout: runTimeout, draftTTL: draftTTL,
		root:    filepath.Join(paths.GetFilesDir(), "sessions"),
		archive: filepath.Join(paths.GetFilesDir(), "archived_sessions"),
		files:   files, storage: storage.NewClient(storageRPC, host.Logger()),
		db: db, logger: host.Logger(),
		agents: agentsv1.NewAgentServiceClient(agents), models: modelsv1.NewModelServiceClient(models),
		projects: projectsv1.NewProjectServiceClient(projects),
		sessions: make(map[string]*session), writeRecord: appendRecord,
	}
	if err := s.loadSessions(ctx); err != nil {
		_ = files.Close()
		return err
	}
	if err := s.cleanupExpiredDrafts(ctx); err != nil {
		host.Logger().WarnContext(ctx, "启动清理过期草稿附件失败", "error", err)
	}
	s.startDraftCleanupLoop()
	host.Defer(s.stop)
	httpx.RegisterRouteProvider(host, &handler{service: s, dialogs: desktopv1.NewDialogServiceClient(dialogs)})
	return nil
}
