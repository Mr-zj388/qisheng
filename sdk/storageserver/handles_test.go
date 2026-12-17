package storageserver

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// 仅替换只读内核快照，便于在两条授权的额度下精确切换实例世代。
type testPlugins struct {
	kernelv1.PluginServiceClient
	statuses map[string]*kernelv1.PluginStatus
}

func (p testPlugins) ListPlugins(context.Context, *kernelv1.ListPluginsRequest, ...grpc.CallOption) (*kernelv1.ListPluginsResponse, error) {
	list := new(kernelv1.ListPluginsResponse)
	for _, plugin := range p.statuses {
		list.Plugins = append(list.Plugins, plugin)
	}
	return list, nil
}

func caller(ctx context.Context, id string) context.Context {
	return metadata.NewIncomingContext(ctx, metadata.Pairs(sdk.IdentityCallerIDKey, id))
}

type quotaFixture struct {
	*Server
	statuses map[string]*kernelv1.PluginStatus
	logs     bytes.Buffer
	req      *storagev1.IssueBlobHandleRequest
}

func setupQuota(t *testing.T) *quotaFixture {
	t.Helper()
	f := &quotaFixture{statuses: make(map[string]*kernelv1.PluginStatus)}
	for _, id := range []string{"notes", "todos", "reader", "leaf"} {
		f.statuses[id] = &kernelv1.PluginStatus{
			Manifest: &kernelv1.Manifest{Id: id}, State: kernelv1.PluginState_PLUGIN_STATE_RUNNING,
		}
	}
	f.Server = newServer(serverOptions{
		pluginsDir: filepath.Join(t.TempDir(), "plugins"), plugins: testPlugins{statuses: f.statuses},
		logger: slog.New(slog.NewTextHandler(&f.logs, nil)), perOwnerLimit: 2, totalLimit: 3,
	})
	for _, owner := range []string{"notes", "todos"} {
		paths, err := f.GetPaths(caller(t.Context(), owner), &storagev1.GetPathsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		store, err := filestore.Open(paths.GetFilesDir())
		if err != nil {
			t.Fatal(err)
		}
		hash, err := store.Put(strings.NewReader("附件"))
		if closeErr := store.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if err != nil {
			t.Fatal(err)
		}
		f.req = &storagev1.IssueBlobHandleRequest{Hash: hash, ReaderPluginId: "reader"}
	}
	return f
}

func (f *quotaFixture) fillNotesQuota(t *testing.T) string {
	t.Helper()
	root, err := f.IssueBlobHandle(caller(t.Context(), "notes"), f.req)
	if err != nil {
		t.Fatal(err)
	}
	req := &storagev1.DelegateBlobHandleRequest{Handle: root.GetHandle(), ReaderPluginId: "leaf"}
	if _, err := f.DelegateBlobHandle(caller(t.Context(), "reader"), req); err != nil {
		t.Fatal(err)
	}
	return root.GetHandle()
}

func TestBlobHandleQuota(t *testing.T) {
	f := setupQuota(t)
	notes, todos, reader := caller(t.Context(), "notes"), caller(t.Context(), "todos"), caller(t.Context(), "reader")
	root := f.fillNotesQuota(t)
	req := &storagev1.DelegateBlobHandleRequest{Handle: root, ReaderPluginId: "leaf"}
	if _, err := f.DelegateBlobHandle(reader, req); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("转授应计入根拥有方的额度: %v", err)
	}
	if !strings.Contains(f.logs.String(), "level=WARN") || !strings.Contains(f.logs.String(), "owner_plugin_id=notes") {
		t.Fatalf("缺少带根拥有方的告警: %s", f.logs.String())
	}
	if _, err := f.IssueBlobHandle(notes, f.req); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("单个拥有方已满仍可签发: %v", err)
	}
	other, err := f.IssueBlobHandle(todos, f.req)
	if err != nil {
		t.Fatalf("另一个拥有方应仍有额度: %v", err)
	}
	if _, err := f.IssueBlobHandle(todos, f.req); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("全局已满仍可签发: %v", err)
	}
	if _, err := f.RevokeBlobHandle(notes, &storagev1.RevokeBlobHandleRequest{Handle: root}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.IssueBlobHandle(notes, f.req); err != nil {
		t.Fatal(err)
	}
	req.Handle = other.GetHandle()
	if _, err := f.DelegateBlobHandle(reader, req); err != nil {
		t.Fatalf("原有授权不得被驱逐，已级联吊销的额度应可复用: %v", err)
	}
}

func TestReclaimInvalidGrants(t *testing.T) {
	for _, changed := range []string{"过期", "notes", "reader"} {
		t.Run(changed, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := setupQuota(t)
				f.fillNotesQuota(t)
				if changed == "过期" {
					time.Sleep(15 * time.Minute)
				} else {
					f.statuses[changed].RestartCount++
				}
				f.fillNotesQuota(t)
			})
		})
	}
}
