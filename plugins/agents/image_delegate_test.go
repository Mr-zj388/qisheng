package agents_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type visionModelStub struct {
	modelsv1.UnimplementedModelServiceServer
	storage *storage.Client

	mu           sync.Mutex
	mode         string // "ok" | "fail" | "cancel"
	seenHandle   string
	seenBytes    []byte
	entered      chan struct{}
	cancelTarget context.CancelFunc
}

func (*visionModelStub) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "models", Version: "0.0.0",
		Provides:     []*kernelv1.ServiceProvision{{ServiceName: modelsv1.ModelService_ServiceDesc.ServiceName}},
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName}},
	}
}

func (m *visionModelStub) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	m.storage = storage.NewClient(storagev1.NewStorageServiceClient(conn), host.Logger())
	modelsv1.RegisterModelServiceServer(host, m)
	return nil
}

func (m *visionModelStub) Chat(req *modelsv1.ChatRequest, stream modelsv1.ModelService_ChatServer) error {
	handle := req.GetImageHandles()["att-1"].GetHandle()
	data, err := m.storage.ReadBytes(stream.Context(), handle, 1<<20)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.seenHandle = handle
	m.seenBytes = data
	mode := m.mode
	cancel := m.cancelTarget
	entered := m.entered
	m.mu.Unlock()
	if entered != nil {
		close(entered)
	}
	switch mode {
	case "fail":
		return status.Error(codes.Unavailable, "上游故障")
	case "cancel":
		if cancel != nil {
			cancel()
		}
		<-stream.Context().Done()
		return stream.Context().Err()
	default:
		return stream.Send(&modelsv1.ChatResponse{Event: &commonv1.RunEvent{
			Event: &commonv1.RunEvent_RunFinished{RunFinished: &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED}},
		}})
	}
}

type storageAgentObserver struct {
	client   agentsv1.AgentServiceClient
	storage  *storage.Client
	filesDir string
}

func (*storageAgentObserver) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "agentimageobserver", Version: "0.0.0",
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: agentsv1.AgentService_ServiceDesc.ServiceName},
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
		},
	}
}

func (o *storageAgentObserver) Start(ctx context.Context, host sdk.Host) error {
	conn, err := host.Dependency(agentsv1.AgentService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	storageConn, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	rpc := storagev1.NewStorageServiceClient(storageConn)
	paths, err := rpc.GetPaths(ctx, &storagev1.GetPathsRequest{})
	if err != nil {
		return err
	}
	o.client = agentsv1.NewAgentServiceClient(conn)
	o.storage = storage.NewClient(rpc, host.Logger())
	o.filesDir = paths.GetFilesDir()
	return nil
}

type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestAdvanceRunDelegatesImageHandleAndRevokes(t *testing.T) {
	var logBuf safeBuffer
	modelStub := &visionModelStub{}
	obs := &storageAgentObserver{}
	opts := plugintest.Options{
		CriticalPluginIDs: []string{"storage", "models", "agents"},
		Logger:            slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if err := plugintest.Start(t, opts, plugintest.NewStorage(t.TempDir()), modelStub, plugintest.WithHelper("agents", nil), obs); err != nil {
		t.Fatal(err)
	}
	store, err := filestore.Open(obs.filesDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	payload := []byte("fake-image-payload-for-delegation")
	hash, err := store.Put(bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defaultAgent, err := obs.client.GetDefaultAgent(t.Context(), &agentsv1.GetDefaultAgentRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var secretHandles []string
	t.Cleanup(func() {
		logs := logBuf.String()
		for _, h := range secretHandles {
			if h != "" && strings.Contains(logs, h) {
				t.Errorf("agents 日志泄露只读文件句柄")
			}
		}
	})

	for _, mode := range []string{"ok", "fail", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			scope := obs.storage.NewScope()
			defer scope.RevokeAll()
			grant, err := scope.Issue(t.Context(), hash, "agents", 0)
			if err != nil {
				t.Fatal(err)
			}
			secretHandles = append(secretHandles, grant.Handle)
			callCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			modelStub.mu.Lock()
			modelStub.mode = mode
			modelStub.seenHandle = ""
			modelStub.seenBytes = nil
			modelStub.entered = make(chan struct{})
			modelStub.cancelTarget = cancel
			modelStub.mu.Unlock()

			stream, err := obs.client.AdvanceRun(callCtx, &agentsv1.AdvanceRunRequest{
				RunId: "run-" + mode,
				Agent: defaultAgent.GetAgent(),
				Model: &commonv1.ModelRef{ProviderId: "demo", ModelId: "vision"},
				ImageHandles: map[string]*modelsv1.ImageHandle{
					"att-1": {Handle: grant.Handle, MimeType: "image/png", SizeBytes: grant.SizeBytes},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			for {
				if _, err := stream.Recv(); err != nil {
					if mode == "ok" && err != io.EOF {
						t.Fatalf("成功路径接收失败: %v", err)
					}
					break
				}
			}
			<-modelStub.entered
			modelStub.mu.Lock()
			childHandle := modelStub.seenHandle
			gotBytes := modelStub.seenBytes
			modelStub.mu.Unlock()
			secretHandles = append(secretHandles, childHandle)
			if !bytes.Equal(gotBytes, payload) {
				t.Fatalf("models 桩未读到完整图片字节: got %q", gotBytes)
			}
			if childHandle == grant.Handle {
				t.Fatal("agents 应转授新子句柄，不得原样转发父句柄")
			}
			// 等待 agents 服务端 defer RevokeAll 完成（取消路径服务端可能略晚于客户端返回）。
			deadline := time.Now().Add(5 * time.Second)
			for {
				_, err := modelStub.storage.ReadBytes(t.Context(), childHandle, 1<<20)
				if status.Code(err) == codes.PermissionDenied {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("路径 %s 结束后子句柄未被吊销，最后错误: %v", mode, err)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}
