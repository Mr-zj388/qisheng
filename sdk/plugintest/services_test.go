package plugintest

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	egressv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/egress/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/secrets/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/storageserver"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
)

func TestMain(m *testing.M) {
	RunHelperMain(m, nil)
}

type serviceCaller struct {
	id, service string
	permissions *kernelv1.Permissions
	host        sdk.Host
}

func (p *serviceCaller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: p.id, Permissions: p.permissions,
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: p.service}},
	}
}

func (p *serviceCaller) Start(_ context.Context, host sdk.Host) error {
	p.host = host
	return nil
}

func (p *serviceCaller) connection(t *testing.T) grpc.ClientConnInterface {
	t.Helper()
	conn, err := p.host.Dependency(p.service)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestStorageDoublePathsFollowCaller(t *testing.T) {
	dir := t.TempDir()
	service := storagev1.StorageService_ServiceDesc.ServiceName
	a, b := &serviceCaller{id: "notes", service: service}, &serviceCaller{id: "todos", service: service}
	if err := Start(t, Options{CriticalPluginIDs: []string{"storage", a.id, b.id}},
		WithHelper("plugintest/storage", dir), a, b); err != nil {
		t.Fatal(err)
	}
	for caller, other := range map[*serviceCaller]*serviceCaller{a: b, b: a} {
		ctx := metadata.AppendToOutgoingContext(t.Context(), "caller-id", other.id, "caller_id", other.id, "x-plugin-id", other.id)
		client := storagev1.NewStorageServiceClient(caller.connection(t))
		for range 2 {
			response, err := client.GetPaths(ctx, &storagev1.GetPathsRequest{})
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(dir, "plugins", caller.id)
			if response.GetDatabasePath() != filepath.Join(dir, caller.id+".db") ||
				response.GetFilesDir() != filepath.Join(dir, "files") {
				t.Fatalf("调用方 %s 获得了错误的存储路径：%v", caller.id, response)
			}
			if info, err := os.Stat(response.GetFilesDir()); err != nil || !info.IsDir() {
				t.Fatalf("文件目录未创建：%v，%v", info, err)
			}
			if _, err := os.Stat(response.GetDatabasePath()); !os.IsNotExist(err) {
				t.Fatalf("数据库应由 SDK 打开时创建：%v", err)
			}
		}
	}
}

func TestStorageDoubleBlobHandle(t *testing.T) {
	service := storagev1.StorageService_ServiceDesc.ServiceName
	a, b := &serviceCaller{id: "notes", service: service}, &serviceCaller{id: "todos", service: service}
	if err := Start(t, Options{CriticalPluginIDs: []string{"storage", a.id, b.id}},
		WithHelper("plugintest/storage", t.TempDir()), a, b); err != nil {
		t.Fatal(err)
	}
	owner := storagev1.NewStorageServiceClient(a.connection(t))
	reader := storagev1.NewStorageServiceClient(b.connection(t))
	paths, err := owner.GetPaths(t.Context(), &storagev1.GetPathsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	store, err := filestore.Open(paths.GetFilesDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	hash, err := store.Put(bytes.NewBufferString("附件"))
	if err != nil {
		t.Fatal(err)
	}
	handle, err := owner.IssueBlobHandle(t.Context(), &storagev1.IssueBlobHandleRequest{Hash: hash, ReaderPluginId: b.id})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := reader.ReadBlob(t.Context(), &storagev1.ReadBlobRequest{Handle: handle.GetHandle()})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := stream.Recv()
	if err != nil || string(frame.GetData()) != "附件" {
		t.Fatalf("存储替身读取附件失败: %v", err)
	}
	if _, err := stream.Recv(); err != io.EOF {
		t.Fatalf("未正常结束读取: %v", err)
	}
}

func TestServiceDoublesRequireCallerIdentity(t *testing.T) {
	// 直接调用契约入口，覆盖内核绑定连接无法产生的无身份请求。
	ctx := metadata.AppendToOutgoingContext(t.Context(), "caller-id", "notes")
	var storage storagev1.StorageServiceServer = &storageserver.Server{}
	var secrets secretsv1.SecretServiceServer = &secretsServer{}
	_, err := storage.GetPaths(ctx, &storagev1.GetPathsRequest{})
	assertServiceError(t, err, codes.PermissionDenied, http.StatusForbidden, "STORAGE_CALLER_REQUIRED")
	_, err = secrets.ListSecrets(ctx, &secretsv1.ListSecretsRequest{})
	assertServiceError(t, err, codes.PermissionDenied, http.StatusForbidden, "SECRET_CALLER_REQUIRED")
}

func TestSecretsDoubleRejectsInvalidUTF8(t *testing.T) {
	// Protobuf 编码拒绝非法 UTF-8，直接调用服务入口才能验证替身自己的校验。
	var secrets secretsv1.SecretServiceServer = &secretsServer{}
	_, err := secrets.GetSecret(t.Context(), &secretsv1.GetSecretRequest{Name: "\xff"})
	assertServiceError(t, err, codes.InvalidArgument, http.StatusUnprocessableEntity, "SECRET_INVALID_NAME")
}

func TestSecretsDoubleContract(t *testing.T) {
	service := secretsv1.SecretService_ServiceDesc.ServiceName
	permissions := &kernelv1.Permissions{SecretNames: []string{"shared"}, SecretNamePrefixes: []string{"providers/"}}
	a := &serviceCaller{id: "notes", service: service, permissions: permissions}
	b := &serviceCaller{id: "todos", service: service, permissions: permissions}
	c := &serviceCaller{id: "search", service: service}
	if err := Start(t, Options{CriticalPluginIDs: []string{"secrets", a.id, b.id, c.id}},
		WithHelper("plugintest/secrets", nil), a, b, c); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	forgedCtx := metadata.AppendToOutgoingContext(ctx, "caller-id", b.id)
	clientA := secretsv1.NewSecretServiceClient(a.connection(t))
	clientB := secretsv1.NewSecretServiceClient(b.connection(t))
	clientC := secretsv1.NewSecretServiceClient(c.connection(t))
	const exact, prefixed = "shared", "providers/team/key"
	aValue, bValue := []byte{0, 1, 255}, []byte{2, 3}
	create := func(client secretsv1.SecretServiceClient, name string, value []byte) {
		t.Helper()
		if _, err := client.CreateSecret(ctx, &secretsv1.CreateSecretRequest{Name: name, Value: value}); err != nil {
			t.Fatal(err)
		}
	}
	assertValue := func(client secretsv1.SecretServiceClient, ctx context.Context, name string, want []byte) {
		t.Helper()
		response, err := client.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: name})
		if err != nil || !bytes.Equal(response.GetValue(), want) {
			t.Fatalf("密钥 %q 未返回调用方保存的值：%v", name, err)
		}
	}
	assertNames := func(client secretsv1.SecretServiceClient, want ...string) {
		t.Helper()
		list, err := client.ListSecrets(ctx, &secretsv1.ListSecretsRequest{})
		if err != nil || !slices.Equal(list.GetNames(), want) {
			t.Fatalf("密钥列表为 %q，预期 %q：%v", list.GetNames(), want, err)
		}
	}

	create(clientB, prefixed, bValue)
	_, err := clientA.GetSecret(forgedCtx, &secretsv1.GetSecretRequest{Name: prefixed})
	assertServiceError(t, err, codes.NotFound, http.StatusNotFound, "SECRET_NOT_FOUND")
	_, err = clientA.UpdateSecret(forgedCtx, &secretsv1.UpdateSecretRequest{Name: prefixed, Value: aValue})
	assertServiceError(t, err, codes.NotFound, http.StatusNotFound, "SECRET_NOT_FOUND")
	_, err = clientA.DeleteSecret(forgedCtx, &secretsv1.DeleteSecretRequest{Name: prefixed})
	assertServiceError(t, err, codes.NotFound, http.StatusNotFound, "SECRET_NOT_FOUND")
	assertNames(clientA)

	create(clientA, exact, aValue)
	create(clientA, prefixed, aValue)
	_, err = clientA.CreateSecret(ctx, &secretsv1.CreateSecretRequest{Name: prefixed, Value: bValue})
	assertServiceError(t, err, codes.AlreadyExists, http.StatusConflict, "SECRET_ALREADY_EXISTS")
	assertValue(clientA, forgedCtx, prefixed, aValue)
	assertNames(clientA, prefixed, exact)
	if _, err := clientA.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: prefixed, Value: bValue}); err != nil {
		t.Fatal(err)
	}
	assertValue(clientA, ctx, prefixed, bValue)
	if _, err := clientA.DeleteSecret(ctx, &secretsv1.DeleteSecretRequest{Name: prefixed}); err != nil {
		t.Fatal(err)
	}
	assertNames(clientA, exact)
	assertValue(clientB, ctx, prefixed, bValue)
	assertNames(clientB, prefixed)
	assertNames(clientC)

	_, err = clientC.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: exact})
	assertServiceError(t, err, codes.PermissionDenied, http.StatusForbidden, "SECRET_NAME_NOT_DECLARED")
	for _, name := range []string{"Shared", "providers", "providers-other/a", "Providers/team/key"} {
		_, err := clientA.CreateSecret(ctx, &secretsv1.CreateSecretRequest{Name: name, Value: aValue})
		assertServiceError(t, err, codes.PermissionDenied, http.StatusForbidden, "SECRET_NAME_NOT_DECLARED")
		_, err = clientA.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: name})
		assertServiceError(t, err, codes.PermissionDenied, http.StatusForbidden, "SECRET_NAME_NOT_DECLARED")
		_, err = clientA.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: name, Value: aValue})
		assertServiceError(t, err, codes.PermissionDenied, http.StatusForbidden, "SECRET_NAME_NOT_DECLARED")
		_, err = clientA.DeleteSecret(ctx, &secretsv1.DeleteSecretRequest{Name: name})
		assertServiceError(t, err, codes.PermissionDenied, http.StatusForbidden, "SECRET_NAME_NOT_DECLARED")
	}
	for _, name := range []string{"", "shared\x00"} {
		_, err := clientA.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: name})
		assertServiceError(t, err, codes.InvalidArgument, http.StatusUnprocessableEntity, "SECRET_INVALID_NAME")
	}
	_, err = clientA.CreateSecret(ctx, &secretsv1.CreateSecretRequest{Name: prefixed})
	assertServiceError(t, err, codes.InvalidArgument, http.StatusUnprocessableEntity, "SECRET_EMPTY_VALUE")
	_, err = clientA.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: exact})
	assertServiceError(t, err, codes.InvalidArgument, http.StatusUnprocessableEntity, "SECRET_EMPTY_VALUE")
}

func TestSecretsDoubleConcurrentCreate(t *testing.T) {
	caller := &serviceCaller{id: "notes", service: secretsv1.SecretService_ServiceDesc.ServiceName,
		permissions: &kernelv1.Permissions{SecretNames: []string{"shared"}}}
	if err := Start(t, Options{CriticalPluginIDs: []string{"secrets", caller.id}},
		WithHelper("plugintest/secrets", nil), caller); err != nil {
		t.Fatal(err)
	}
	client := secretsv1.NewSecretServiceClient(caller.connection(t))
	const attempts = 8
	start, results := make(chan struct{}), make(chan error, attempts)
	for range attempts {
		go func() {
			<-start
			_, err := client.CreateSecret(t.Context(), &secretsv1.CreateSecretRequest{Name: "shared", Value: []byte{1}})
			results <- err
		}()
	}
	close(start)
	successes := 0
	for range attempts {
		if err := <-results; err == nil {
			successes++
		} else {
			assertServiceError(t, err, codes.AlreadyExists, http.StatusConflict, "SECRET_ALREADY_EXISTS")
		}
	}
	if successes != 1 {
		t.Fatalf("同一密钥新增成功 %d 次，预期 1 次", successes)
	}
}

func TestEgressDoubleAlwaysDirect(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.test:8080")
	t.Setenv("HTTPS_PROXY", "http://secure-proxy.test:8080")
	t.Setenv("NO_PROXY", "")
	caller := &serviceCaller{id: "notes", service: egressv1.EgressService_ServiceDesc.ServiceName}
	if err := Start(t, Options{CriticalPluginIDs: []string{"egress", caller.id}},
		WithHelper("plugintest/egress", nil), caller); err != nil {
		t.Fatal(err)
	}
	client := egressv1.NewEgressServiceClient(caller.connection(t))
	for _, target := range []string{"http://origin.test", "https://origin.test:8443", "http://127.0.0.1:8080"} {
		response, err := client.ResolveRoute(t.Context(), &egressv1.ResolveRouteRequest{Url: target})
		if err != nil || response == nil || response.GetProxyUrl() != "" {
			t.Fatalf("%s 应直连，实际路由：%v，错误：%v", target, response, err)
		}
	}
}

func assertServiceError(t *testing.T, err error, grpcCode codes.Code, httpCode int, code string) {
	t.Helper()
	got, ok := errs.FromGRPC(err)
	if !ok || got.GRPCCode != grpcCode || got.HTTPStatus != httpCode || got.Code != code {
		t.Fatalf("预期错误 %s（gRPC %s，HTTP %d），得到 %v", code, grpcCode, httpCode, err)
	}
}
