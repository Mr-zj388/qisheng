package storage_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"go.yaml.in/yaml/v4"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type blobClients struct {
	owner, reader, other storagev1.StorageServiceClient
	hash, dir            string
}

func storageConsumer(id string, client *storagev1.StorageServiceClient) consumer {
	return consumer{id: id, start: func(_ context.Context, host sdk.Host) error {
		conn, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
		if err != nil {
			return err
		}
		*client = storagev1.NewStorageServiceClient(conn)
		return nil
	}}
}

func startBlobStorage(t *testing.T, data []byte, extra ...sdk.Plugin) *blobClients {
	t.Helper()
	var clients blobClients
	dataDir := t.TempDir()
	var config yaml.Node
	if err := config.Encode(map[string]string{"dataDir": dataDir}); err != nil {
		t.Fatal(err)
	}
	options := plugintest.Options{
		DataDir:           dataDir,
		CriticalPluginIDs: []string{"storage", "other"},
		ProfileConfig:     map[string]yaml.Node{"storage": config},
	}
	plugins := append(extra, plugintest.WithHelper("storage", nil),
		storageConsumer("owner", &clients.owner), storageConsumer("reader", &clients.reader), storageConsumer("other", &clients.other))
	if err := plugintest.Start(t, options, plugins...); err != nil {
		t.Fatal(err)
	}
	paths, err := clients.owner.GetPaths(t.Context(), &storagev1.GetPathsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	clients.dir = paths.GetFilesDir()
	store, err := filestore.Open(clients.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	clients.hash, err = store.Put(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return &clients
}

func (c *blobClients) issue(t *testing.T, ttl time.Duration) *storagev1.IssueBlobHandleResponse {
	t.Helper()
	resp, err := c.owner.IssueBlobHandle(t.Context(), &storagev1.IssueBlobHandleRequest{
		Hash: c.hash, ReaderPluginId: "reader", TtlMs: ttl.Milliseconds(),
	})
	if err != nil || resp.GetHandle() == "" {
		t.Fatalf("签发只读文件句柄失败: %v", err)
	}
	return resp
}

func TestReadBlobLargeFile(t *testing.T) {
	data := bytes.Repeat([]byte("附件01234"), 1<<19)
	var leaf storagev1.StorageServiceClient
	clients := startBlobStorage(t, data, storageConsumer("leaf", &leaf))
	begin := time.Now()
	issued := clients.issue(t, 0)
	if issued.GetSizeBytes() != int64(len(data)) {
		t.Fatalf("文件大小为 %d，期望 %d", issued.GetSizeBytes(), len(data))
	}
	expires := issued.GetExpiresAt().AsTime()
	if expires.Before(begin.Add(15*time.Minute)) || expires.After(time.Now().Add(15*time.Minute)) {
		t.Fatalf("默认过期时间应为签发后 15 分钟，得到 %v", expires)
	}
	next := delegate(t, clients.reader, issued.GetHandle(), "other")
	token := delegate(t, clients.other, next, "leaf")
	stream, err := leaf.ReadBlob(t.Context(), &storagev1.ReadBlobRequest{Handle: token})
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	for {
		frame, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(frame.GetData()) == 0 || proto.Size(frame) > 256*1024 {
			t.Fatalf("分块消息大小有误: %d", proto.Size(frame))
		}
		got.Write(frame.GetData())
	}
	if !bytes.Equal(got.Bytes(), data) {
		t.Fatalf("读取内容与写入不符，得到 %d 字节，期望 %d 字节", got.Len(), len(data))
	}
}

func readBlobStatus(t *testing.T, client storagev1.StorageServiceClient, handle string) codes.Code {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, sdk.IdentityCallerIDKey, "reader")
	stream, err := client.ReadBlob(ctx, &storagev1.ReadBlobRequest{Handle: handle})
	if err == nil {
		_, err = stream.Recv()
	}
	return status.Code(err)
}

func TestBlobHandlePermissionsAndRevocation(t *testing.T) {
	c := startBlobStorage(t, []byte("仅供获授权的读方读取"))
	for _, caller := range []storagev1.StorageServiceClient{c.owner, c.reader} {
		token := c.issue(t, 0).GetHandle()
		if got := readBlobStatus(t, c.other, token); got != codes.PermissionDenied {
			t.Fatalf("伪造读方身份得到 %v", got)
		}
		if got := readBlobStatus(t, c.owner, token); got != codes.PermissionDenied {
			t.Fatalf("拥有方不应凭读方句柄读取，得到 %v", got)
		}
		req := &storagev1.RevokeBlobHandleRequest{Handle: token}
		if _, err := c.other.RevokeBlobHandle(t.Context(), req); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("第三方吊销应被拒绝，得到 %v", err)
		}
		if got := readBlobStatus(t, c.reader, token); got != codes.OK {
			t.Fatalf("越权吊销不应影响读方，得到 %v", got)
		}
		if _, err := caller.RevokeBlobHandle(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		if got := readBlobStatus(t, c.reader, token); got != codes.PermissionDenied {
			t.Fatalf("吊销后读取应被拒绝，得到 %v", got)
		}
		if _, err := caller.RevokeBlobHandle(t.Context(), req); err != nil {
			t.Fatalf("重复吊销应成功: %v", err)
		}
	}
}

func TestBlobHandleTTL(t *testing.T) {
	c := startBlobStorage(t, []byte("短期授权"))
	for _, ttl := range []int64{-1, time.Hour.Milliseconds() + 1, 1<<63 - 1} {
		_, err := c.owner.IssueBlobHandle(t.Context(), &storagev1.IssueBlobHandleRequest{
			Hash: c.hash, ReaderPluginId: "reader", TtlMs: ttl,
		})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("应拒绝无效的有效期 %d，得到 %v", ttl, err)
		}
	}
	short := c.issue(t, time.Millisecond)
	time.Sleep(2 * time.Millisecond)
	if got := readBlobStatus(t, c.reader, short.GetHandle()); got != codes.PermissionDenied {
		t.Fatalf("过期句柄不应可读，得到 %v", got)
	}
}

type controlServer struct{ host sdk.Host }

func (*controlServer) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:          "server",
		Permissions: &kernelv1.Permissions{SetRequester: true},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: kernelv1.PluginControlService_ServiceDesc.ServiceName},
			{ServiceName: kernelv1.PluginService_ServiceDesc.ServiceName},
		},
	}
}

func (s *controlServer) Start(_ context.Context, host sdk.Host) error {
	s.host = host
	return nil
}

func (server *controlServer) restart(t *testing.T, id string, whileDisabled func()) {
	t.Helper()
	controlConn, err := server.host.Dependency(kernelv1.PluginControlService_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	control := kernelv1.NewPluginControlServiceClient(controlConn)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ctx = server.host.WithRequester(ctx, &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
	})
	if _, err := control.DisablePlugin(ctx, &kernelv1.DisablePluginRequest{PluginId: id}); err != nil {
		t.Fatal(err)
	}
	whileDisabled()
	conn, err := server.host.Dependency(kernelv1.PluginService_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	plugins := kernelv1.NewPluginServiceClient(conn)
	list, err := plugins.ListPlugins(ctx, &kernelv1.ListPluginsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := control.EnablePlugin(ctx, &kernelv1.EnablePluginRequest{PluginId: id}); err != nil {
		t.Fatal(err)
	}
	changes, err := plugins.WatchPluginStates(ctx, &kernelv1.WatchPluginStatesRequest{AfterSequence: list.GetLastSequence()})
	if err != nil {
		t.Fatal(err)
	}
	for {
		event, err := changes.Recv()
		if err != nil {
			t.Fatal(err)
		}
		change := event.GetChange()
		if change.GetPluginId() == id && change.GetState() == kernelv1.PluginState_PLUGIN_STATE_RUNNING {
			return
		}
	}
}

func TestBlobHandlesExpireOnRestart(t *testing.T) {
	for _, id := range []string{"reader", "owner"} {
		t.Run(id, func(t *testing.T) {
			server := new(controlServer)
			c := startBlobStorage(t, []byte("实例隔离"), server)
			first, second := c.issue(t, 0).GetHandle(), c.issue(t, 0).GetHandle()
			if first == second {
				t.Fatal("重复签发应使用不同令牌")
			}
			child := delegate(t, c.reader, first, "other")
			server.restart(t, id, func() {
				if got := readBlobStatus(t, c.other, child); got != codes.PermissionDenied {
					t.Fatalf("上游停用期间派生句柄应不可用，得到 %v", got)
				}
				if id == "reader" {
					_, err := c.owner.IssueBlobHandle(t.Context(), &storagev1.IssueBlobHandleRequest{Hash: c.hash, ReaderPluginId: id})
					if status.Code(err) != codes.FailedPrecondition {
						t.Errorf("停用期间不应签发句柄，得到 %v", err)
					}
				}
			})
			for _, token := range []string{first, second} {
				if got := readBlobStatus(t, c.reader, token); got != codes.PermissionDenied {
					t.Errorf("重启后原句柄应失效，得到 %v", got)
				}
			}
			if got := readBlobStatus(t, c.other, child); got != codes.PermissionDenied {
				t.Fatalf("上游重启后派生句柄应失效，得到 %v", got)
			}
			if got := readBlobStatus(t, c.reader, c.issue(t, 0).GetHandle()); got != codes.OK {
				t.Fatalf("新实例应能使用新句柄，得到 %v", got)
			}
		})
	}
}

func TestBlobHandleChecksOwnershipAndIntegrity(t *testing.T) {
	content := []byte("只属于拥有方的内容")
	c := startBlobStorage(t, content)
	ctx := metadata.AppendToOutgoingContext(t.Context(), sdk.IdentityCallerIDKey, "owner")
	_, err := c.other.IssueBlobHandle(ctx, &storagev1.IssueBlobHandleRequest{Hash: c.hash, ReaderPluginId: "reader"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("不能用伪造的拥有方身份签发其他插件的文件，得到 %v", err)
	}
	for _, hash := range []string{"", "../" + c.hash, "files\\" + c.hash} {
		_, err := c.owner.IssueBlobHandle(ctx, &storagev1.IssueBlobHandleRequest{Hash: hash, ReaderPluginId: "reader"})
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("非法哈希 %q 应被拒绝，得到 %v", hash, err)
		}
	}
	token := c.issue(t, 0).GetHandle()
	path := filepath.Join(c.dir, c.hash[:2], c.hash)
	// 保持长度相同，单独验证流末的哈希检查。
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), len(content)), 0o600); err != nil {
		t.Fatal(err)
	}
	stream, err := c.reader.ReadBlob(ctx, &storagev1.ReadBlobRequest{Handle: token})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatalf("应在流末尾校验内容: %v", err)
	}
	if _, err := stream.Recv(); status.Code(err) != codes.DataLoss {
		t.Fatalf("损坏文件应以 DataLoss 结束流，得到 %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := readBlobStatus(t, c.reader, token); got != codes.NotFound {
		t.Fatalf("文件已删除应明确报错，得到 %v", got)
	}
}

func TestReadBlobRejectsSizeMismatch(t *testing.T) {
	content := []byte("abc")
	c := startBlobStorage(t, content)
	store, err := filestore.Open(c.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	for _, tc := range []struct {
		name           string
		size, wantSent int64
	}{
		{"超长", 1, 0},
		{"偏短", 4, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Truncate(filepath.Join(c.dir, c.hash[:2], c.hash), tc.size); err != nil {
				t.Fatal(err)
			}
			root := c.issue(t, 0)
			child, err := c.reader.DelegateBlobHandle(t.Context(), &storagev1.DelegateBlobHandleRequest{
				Handle: root.GetHandle(), ReaderPluginId: "other",
			})
			if err != nil || root.GetSizeBytes() != tc.size || child.GetSizeBytes() != tc.size {
				t.Fatalf("根句柄和子句柄应记录 %d 字节，得到 %d 和 %d，错误 %v", tc.size, root.GetSizeBytes(), child.GetSizeBytes(), err)
			}
			// 恢复原始内容，令 SHA-256 匹配，但长度与签发时不同。
			if _, err := store.Put(bytes.NewReader(content)); err != nil {
				t.Fatal(err)
			}
			check := func(client storagev1.StorageServiceClient, token string) {
				t.Helper()
				stream, err := client.ReadBlob(t.Context(), &storagev1.ReadBlobRequest{Handle: token})
				if err != nil {
					t.Fatal(err)
				}
				var received int64
				for err == nil {
					var frame *storagev1.ReadBlobResponse
					frame, err = stream.Recv()
					received += int64(len(frame.GetData()))
				}
				if status.Code(err) != codes.DataLoss || received != tc.wantSent {
					t.Errorf("声明 %d 字节，收到 %d 字节，结束状态 %v，期望 %d 字节后返回 DataLoss", tc.size, received, err, tc.wantSent)
				}
			}
			check(c.reader, root.GetHandle())
			check(c.other, child.GetHandle())
		})
	}
}

func TestBlobHandleRejectsSymlinkEscape(t *testing.T) {
	for _, target := range []string{"文件", "哈希目录", "文件目录", "拥有方目录", "插件目录"} {
		t.Run(target, func(t *testing.T) {
			c := startBlobStorage(t, []byte("签发时合法"))
			token := c.issue(t, 0).GetHandle()
			owner := filepath.Dir(c.dir)
			path := map[string]string{
				"文件": filepath.Join(c.dir, c.hash[:2], c.hash), "文件目录": c.dir,
				"哈希目录":  filepath.Join(c.dir, c.hash[:2]),
				"拥有方目录": owner, "插件目录": filepath.Dir(owner),
			}[target]
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.Rename(path, outside); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, path); err != nil {
				t.Skipf("当前环境无法创建符号链接: %v", err)
			}
			if got := readBlobStatus(t, c.reader, token); got != codes.PermissionDenied {
				t.Errorf("读取时应拦截目录逃逸，得到 %v", got)
			}
			_, err := c.owner.IssueBlobHandle(t.Context(), &storagev1.IssueBlobHandleRequest{Hash: c.hash, ReaderPluginId: "reader"})
			if status.Code(err) != codes.PermissionDenied {
				t.Errorf("签发时应拦截目录逃逸，得到 %v", err)
			}
		})
	}
}

func TestDelegateBlobHandle(t *testing.T) {
	c := startBlobStorage(t, []byte("abc"))
	root := c.issue(t, time.Minute)
	req := &storagev1.DelegateBlobHandleRequest{Handle: root.GetHandle(), ReaderPluginId: "other"}
	if _, err := c.owner.DelegateBlobHandle(t.Context(), req); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("只有当前读方可以转授，得到 %v", err)
	}
	child, err := c.reader.DelegateBlobHandle(t.Context(), req)
	if err != nil || child.GetSizeBytes() != 3 || !proto.Equal(child.GetExpiresAt(), root.GetExpiresAt()) {
		t.Fatalf("子句柄应继承大小和到期时间，错误 %v", err)
	}
	if got := readBlobStatus(t, c.other, child.GetHandle()); got != codes.OK {
		t.Fatalf("下游读取失败: %v", got)
	}
	req.TtlMs = 1<<63 - 1
	clamped, err := c.reader.DelegateBlobHandle(t.Context(), req)
	if err != nil || !proto.Equal(clamped.GetExpiresAt(), root.GetExpiresAt()) {
		t.Fatalf("过长的有效期应截断到父句柄到期时间: %v", err)
	}
	req.TtlMs = 1
	short, err := c.reader.DelegateBlobHandle(t.Context(), req)
	if err != nil || !short.GetExpiresAt().AsTime().Before(root.GetExpiresAt().AsTime()) {
		t.Fatalf("子句柄应能指定更短的有效期: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	if readBlobStatus(t, c.other, short.GetHandle()) != codes.PermissionDenied || readBlobStatus(t, c.reader, root.GetHandle()) != codes.OK {
		t.Fatal("子句柄到期应只使自身失效")
	}
	req.TtlMs = -1
	if _, err := c.reader.DelegateBlobHandle(t.Context(), req); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("应拒绝负的转授有效期: %v", err)
	}
	req.TtlMs, req.ReaderPluginId = 0, ""
	if _, err := c.reader.DelegateBlobHandle(t.Context(), req); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("转授必须指定读方: %v", err)
	}
	if _, err := c.owner.IssueBlobHandle(t.Context(), &storagev1.IssueBlobHandleRequest{Hash: c.hash}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("签发必须指定读方: %v", err)
	}
}

func delegate(t *testing.T, caller storagev1.StorageServiceClient, token, reader string) string {
	t.Helper()
	resp, err := caller.DelegateBlobHandle(t.Context(), &storagev1.DelegateBlobHandleRequest{
		Handle: token, ReaderPluginId: reader,
	})
	if err != nil {
		t.Fatalf("转授给 %s: %v", reader, err)
	}
	return resp.GetHandle()
}

func TestBlobDelegationLimits(t *testing.T) {
	var hops [9]storagev1.StorageServiceClient
	var plugins []sdk.Plugin
	for i := range hops {
		plugins = append(plugins, storageConsumer(fmt.Sprintf("hop%d", i), &hops[i]))
	}
	c := startBlobStorage(t, []byte("逐跳读取"), plugins...)
	token := c.issue(t, 0).GetHandle()
	caller := c.reader
	for i := range 8 {
		token = delegate(t, caller, token, fmt.Sprintf("hop%d", i))
		caller = hops[i]
	}
	if got := readBlobStatus(t, caller, token); got != codes.OK {
		t.Fatalf("第八次转授应可读，得到 %v", got)
	}
	_, err := caller.DelegateBlobHandle(t.Context(), &storagev1.DelegateBlobHandleRequest{Handle: token, ReaderPluginId: "hop8"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("第九次转授应被拒绝，得到 %v", err)
	}
}

func TestDelegatorRevokesOnlyDirectGrant(t *testing.T) {
	var leaf storagev1.StorageServiceClient
	c := startBlobStorage(t, []byte("逐跳回收"), storageConsumer("leaf", &leaf))
	root := c.issue(t, 0).GetHandle()
	branch := delegate(t, c.reader, root, "other")
	child := delegate(t, c.other, branch, "leaf")
	revoke := &storagev1.RevokeBlobHandleRequest{Handle: child}
	if _, err := c.reader.RevokeBlobHandle(t.Context(), revoke); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("不能越过直接转授方吊销孙句柄: %v", err)
	}
	if readBlobStatus(t, c.other, child) != codes.PermissionDenied {
		t.Fatal("转授方不能读取子句柄")
	}
	if _, err := c.other.RevokeBlobHandle(t.Context(), revoke); err != nil {
		t.Fatalf("直接转授方应能回收子句柄: %v", err)
	}
	if readBlobStatus(t, leaf, child) != codes.PermissionDenied || readBlobStatus(t, c.other, branch) != codes.OK {
		t.Fatal("回收子句柄须立即失效且不影响父句柄")
	}
}

func TestBlobHandleRevokeSubtree(t *testing.T) {
	var leaf storagev1.StorageServiceClient
	c := startBlobStorage(t, []byte("分支隔离"), storageConsumer("leaf", &leaf))
	root := c.issue(t, 0).GetHandle()
	branch := delegate(t, c.reader, root, "other")
	child := delegate(t, c.other, branch, "leaf")
	sibling := delegate(t, c.reader, root, "leaf")
	for _, id := range []string{"owner", "reader", "other"} {
		_, err := c.other.DelegateBlobHandle(t.Context(), &storagev1.DelegateBlobHandleRequest{Handle: branch, ReaderPluginId: id})
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("不允许转回 %s，得到 %v", id, err)
		}
	}
	if _, err := c.reader.RevokeBlobHandle(t.Context(), &storagev1.RevokeBlobHandleRequest{Handle: branch}); err != nil {
		t.Fatal(err)
	}
	if readBlobStatus(t, c.other, branch) != codes.PermissionDenied || readBlobStatus(t, leaf, child) != codes.PermissionDenied {
		t.Fatal("吊销分支必须同时使其后代失效")
	}
	if readBlobStatus(t, c.reader, root) != codes.OK || readBlobStatus(t, leaf, sibling) != codes.OK {
		t.Fatal("吊销分支不应影响根或兄弟句柄")
	}
	if _, err := c.owner.RevokeBlobHandle(t.Context(), &storagev1.RevokeBlobHandleRequest{Handle: root}); err != nil {
		t.Fatal(err)
	}
	if readBlobStatus(t, leaf, sibling) != codes.PermissionDenied {
		t.Fatal("原拥有方吊销根句柄后应使全部后代失效")
	}
}

func TestRevokeAncestorDuringStream(t *testing.T) {
	c := startBlobStorage(t, make([]byte, 6<<20))
	root := c.issue(t, 0).GetHandle()
	token := delegate(t, c.reader, root, "other")
	stream, err := c.other.ReadBlob(t.Context(), &storagev1.ReadBlobRequest{Handle: token})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.owner.RevokeBlobHandle(t.Context(), &storagev1.RevokeBlobHandleRequest{Handle: root}); err != nil {
		t.Fatal(err)
	}
	// 已经进入传输缓冲的帧仍可能到达，流不能正常完成。
	for {
		if _, err := stream.Recv(); err != nil {
			if status.Code(err) != codes.PermissionDenied {
				t.Fatalf("吊销祖先后应中止在途读取，得到 %v", err)
			}
			break
		}
	}
}
