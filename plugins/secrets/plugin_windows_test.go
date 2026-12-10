package secrets_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Mr-zj388/qisheng/plugins/secrets"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/secrets/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"secrets": func(json.RawMessage) (sdk.Plugin, error) { return secrets.New("test"), nil },
	})
}

type consumer struct {
	id       string
	names    []string
	prefixes []string
	client   secretsv1.SecretServiceClient
}

func (p *consumer) Manifest() *kernelv1.Manifest {
	manifest := &kernelv1.Manifest{
		Id:           p.id,
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: secretsv1.SecretService_ServiceDesc.ServiceName}},
	}
	if len(p.names) > 0 || len(p.prefixes) > 0 {
		manifest.Permissions = &kernelv1.Permissions{
			SecretNames: p.names, SecretNamePrefixes: p.prefixes,
		}
	}
	return manifest
}

func (p *consumer) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(secretsv1.SecretService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	p.client = secretsv1.NewSecretServiceClient(conn)
	return nil
}

func startSecrets(t *testing.T, dataDir string, logger *slog.Logger, consumers ...*consumer) {
	t.Helper()
	plugins := []sdk.Plugin{plugintest.NewStorage(dataDir), plugintest.WithHelper("secrets", nil)}
	criticalIDs := []string{"storage", "secrets"}
	for _, p := range consumers {
		plugins = append(plugins, p)
		criticalIDs = append(criticalIDs, p.id)
	}
	if err := plugintest.Start(t, plugintest.Options{Logger: logger, CriticalPluginIDs: criticalIDs}, plugins...); err != nil {
		t.Fatal(err)
	}
}

func TestSecretCRUDAndPermissions(t *testing.T) {
	t.Parallel()
	p := &consumer{id: "notes", names: []string{"api_key", "unused"}}
	startSecrets(t, t.TempDir(), nil, p)
	ctx := t.Context()
	value := []byte("test-initial-value")
	createSecret(t, p.client, "api_key", value)
	assertSecretValue(t, p.client, ctx, "api_key", value)

	_, err := p.client.CreateSecret(ctx, &secretsv1.CreateSecretRequest{Name: "api_key", Value: []byte("test-duplicate-value")})
	assertSecretError(t, err, codes.AlreadyExists, "SECRET_ALREADY_EXISTS")
	assertSecretValue(t, p.client, ctx, "api_key", value)

	updated := []byte("test-updated-value")
	if _, err := p.client.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: "api_key", Value: updated}); err != nil {
		t.Fatalf("更新已保存的密钥失败：%v", err)
	}
	assertSecretValue(t, p.client, ctx, "api_key", updated)

	// 大小写不同的名称也属于未声明的名称。
	_, err = p.client.CreateSecret(ctx, &secretsv1.CreateSecretRequest{Name: "API_KEY", Value: value})
	assertSecretError(t, err, codes.PermissionDenied, "SECRET_NAME_NOT_DECLARED")
	_, err = p.client.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: "API_KEY"})
	assertSecretError(t, err, codes.PermissionDenied, "SECRET_NAME_NOT_DECLARED")
	_, err = p.client.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: "API_KEY", Value: value})
	assertSecretError(t, err, codes.PermissionDenied, "SECRET_NAME_NOT_DECLARED")
	_, err = p.client.DeleteSecret(ctx, &secretsv1.DeleteSecretRequest{Name: "API_KEY"})
	assertSecretError(t, err, codes.PermissionDenied, "SECRET_NAME_NOT_DECLARED")

	_, err = p.client.CreateSecret(ctx, &secretsv1.CreateSecretRequest{Name: "unused"})
	assertSecretError(t, err, codes.InvalidArgument, "SECRET_EMPTY_VALUE")
	_, err = p.client.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: "api_key"})
	assertSecretError(t, err, codes.InvalidArgument, "SECRET_EMPTY_VALUE")
	for _, name := range []string{"", "api_key\x00"} {
		_, err = p.client.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: name})
		assertSecretError(t, err, codes.InvalidArgument, "SECRET_INVALID_NAME")
	}
	_, err = p.client.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: "unused", Value: value})
	assertSecretError(t, err, codes.NotFound, "SECRET_NOT_FOUND")

	if _, err := p.client.DeleteSecret(ctx, &secretsv1.DeleteSecretRequest{Name: "api_key"}); err != nil {
		t.Fatalf("删除已保存的密钥失败：%v", err)
	}
	_, err = p.client.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: "api_key"})
	assertSecretError(t, err, codes.NotFound, "SECRET_NOT_FOUND")
	_, err = p.client.DeleteSecret(ctx, &secretsv1.DeleteSecretRequest{Name: "api_key"})
	assertSecretError(t, err, codes.NotFound, "SECRET_NOT_FOUND")
	assertSecretNames(t, p.client)
}

func TestSecretRejectsInvalidUTF8InProcess(t *testing.T) {
	t.Parallel()
	caller := &consumer{id: "notes", names: []string{"api_key"}}
	if err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{caller.id}},
		plugintest.NewStorage(t.TempDir()), secrets.New("test"), caller); err != nil {
		t.Fatal(err)
	}
	// Protobuf 在线路上先拒绝非法 UTF-8，进程内仍要校验直接传入的消息。
	_, err := caller.client.GetSecret(t.Context(), &secretsv1.GetSecretRequest{Name: "\xff"})
	assertSecretError(t, err, codes.InvalidArgument, "SECRET_INVALID_NAME")
}

func TestSecretNamespaceAndListing(t *testing.T) {
	a := &consumer{id: "notes", names: []string{"shared", "zeta", "alpha", "unused", "todos_only"}}
	b := &consumer{id: "todos", names: []string{"shared", "todos_only"}}
	noPermissions := &consumer{id: "search"}
	valueA, valueB := []byte("test-notes-private-marker"), []byte("test-todos-private-marker")
	var logs bytes.Buffer
	t.Cleanup(func() {
		assertNoSecretValue(t, logs.Bytes(), valueA, valueB)
	})
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	startSecrets(t, t.TempDir(), logger, a, b, noPermissions)
	createSecret(t, b.client, "shared", valueB)
	createSecret(t, b.client, "todos_only", valueB)
	ctx := metadata.AppendToOutgoingContext(t.Context(), "caller-id", b.id, "caller_id", b.id, "x-plugin-id", b.id)
	_, err := a.client.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: "shared"})
	assertSecretError(t, err, codes.NotFound, "SECRET_NOT_FOUND")
	assertNoSecretValue(t, []byte(err.Error()), valueA, valueB)
	_, err = a.client.DeleteSecret(ctx, &secretsv1.DeleteSecretRequest{Name: "todos_only"})
	assertSecretError(t, err, codes.NotFound, "SECRET_NOT_FOUND")
	_, err = noPermissions.client.GetSecret(t.Context(), &secretsv1.GetSecretRequest{Name: "shared"})
	assertSecretError(t, err, codes.PermissionDenied, "SECRET_NAME_NOT_DECLARED")

	for _, name := range []string{"shared", "zeta", "alpha"} {
		createSecret(t, a.client, name, valueA)
	}
	assertSecretValue(t, a.client, ctx, "shared", valueA)
	assertSecretValue(t, b.client, t.Context(), "shared", valueB)
	assertSecretNames(t, b.client, "shared", "todos_only")
	assertSecretNames(t, noPermissions.client)

	response := assertSecretNames(t, a.client, "alpha", "shared", "zeta")
	payload, err := (protojson.MarshalOptions{EmitUnpopulated: true}).Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	assertNoSecretValue(t, payload, valueA, valueB)
	if !bytes.Equal(bytes.ReplaceAll(payload, []byte(" "), nil), []byte(`{"names":["alpha","shared","zeta"]}`)) {
		t.Fatal("列表响应应只有密钥名字段")
	}
}

func TestSecretNamePrefixCRUDAndIsolation(t *testing.T) {
	const name = "providers/a/api-key"
	a := &consumer{id: "notes", prefixes: []string{"providers/"}}
	b := &consumer{id: "todos", prefixes: []string{"providers/"}}
	startSecrets(t, t.TempDir(), nil, a, b)
	valueA, valueB := []byte("test-notes-key"), []byte("test-todos-key")
	createSecret(t, b.client, name, valueB)
	ctx := metadata.AppendToOutgoingContext(t.Context(), "caller-id", b.id)

	assertSecretNames(t, a.client)
	_, err := a.client.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: name})
	assertSecretError(t, err, codes.NotFound, "SECRET_NOT_FOUND")
	_, err = a.client.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: name, Value: valueA})
	assertSecretError(t, err, codes.NotFound, "SECRET_NOT_FOUND")
	_, err = a.client.DeleteSecret(ctx, &secretsv1.DeleteSecretRequest{Name: name})
	assertSecretError(t, err, codes.NotFound, "SECRET_NOT_FOUND")

	createSecret(t, a.client, name, valueA)
	assertSecretValue(t, a.client, ctx, name, valueA)
	assertSecretNames(t, a.client, name)
	updated := []byte("test-notes-key-updated")
	if _, err := a.client.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: name, Value: updated}); err != nil {
		t.Fatalf("更新前缀范围内的密钥失败：%v", err)
	}
	assertSecretValue(t, a.client, ctx, name, updated)
	assertSecretNames(t, a.client, name)
	if _, err := a.client.DeleteSecret(ctx, &secretsv1.DeleteSecretRequest{Name: name}); err != nil {
		t.Fatalf("删除前缀范围内的密钥失败：%v", err)
	}
	_, err = a.client.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: name})
	assertSecretError(t, err, codes.NotFound, "SECRET_NOT_FOUND")
	assertSecretNames(t, a.client)
	assertSecretValue(t, b.client, t.Context(), name, valueB)
	assertSecretNames(t, b.client, name)

	for _, name := range []string{"providers", "providers-other/a/api-key", "Providers/a/api-key"} {
		t.Run(name, func(t *testing.T) {
			_, err := a.client.CreateSecret(ctx, &secretsv1.CreateSecretRequest{Name: name, Value: valueA})
			assertSecretError(t, err, codes.PermissionDenied, "SECRET_NAME_NOT_DECLARED")
			_, err = a.client.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: name})
			assertSecretError(t, err, codes.PermissionDenied, "SECRET_NAME_NOT_DECLARED")
			_, err = a.client.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: name, Value: valueA})
			assertSecretError(t, err, codes.PermissionDenied, "SECRET_NAME_NOT_DECLARED")
			_, err = a.client.DeleteSecret(ctx, &secretsv1.DeleteSecretRequest{Name: name})
			assertSecretError(t, err, codes.PermissionDenied, "SECRET_NAME_NOT_DECLARED")
		})
	}
}

func TestSecretDPAPIRoundTripAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	value := []byte{0x00, 0xff, 0x01, 0x80}
	const retainedPrefix = "providers/team_2-a/"
	const retainedName = retainedPrefix + "api-key"
	const retiredName = "providers/b/api-key"
	t.Run("保存密钥", func(t *testing.T) {
		p := &consumer{id: "notes", names: []string{"密钥", "retired"}, prefixes: []string{"providers/"}}
		startSecrets(t, dir, nil, p)
		createSecret(t, p.client, "密钥", value)
		createSecret(t, p.client, "retired", value)
		createSecret(t, p.client, retainedName, value)
		createSecret(t, p.client, retiredName, value)
	})
	t.Run("重启后按新清单读取", func(t *testing.T) {
		p := &consumer{id: "notes", names: []string{"密钥"}, prefixes: []string{retainedPrefix}}
		startSecrets(t, dir, nil, p)
		assertSecretValue(t, p.client, t.Context(), "密钥", value)
		assertSecretValue(t, p.client, t.Context(), retainedName, value)
		assertSecretNames(t, p.client, retainedName, "密钥")
		for _, name := range []string{"retired", retiredName} {
			_, err := p.client.GetSecret(t.Context(), &secretsv1.GetSecretRequest{Name: name})
			assertSecretError(t, err, codes.PermissionDenied, "SECRET_NAME_NOT_DECLARED")
		}
	})
}

func TestSecretDPAPIRejectsRelocatedCiphertext(t *testing.T) {
	dir := t.TempDir()
	a := &consumer{id: "notes", names: []string{"shared", "other_name"}}
	b := &consumer{id: "todos", names: []string{"shared"}}
	value := []byte("test-relocation-private-marker")
	t.Run("保存目标位置的密钥", func(t *testing.T) {
		startSecrets(t, dir, nil, a, b)
		createSecret(t, a.client, "shared", value)
		createSecret(t, a.client, "other_name", value)
		createSecret(t, b.client, "shared", value)
	})

	// 按验收场景从磁盘替换密文，后续解密仍通过插件公开契约观察。
	t.Run("复制密文到另一个插件和另一个名称", func(t *testing.T) {
		db, err := sql.Open("sqlite", filepath.Join(dir, "plugins", "secrets", "secrets.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		})
		var ciphertext []byte
		err = db.QueryRowContext(t.Context(), "SELECT ciphertext FROM secrets WHERE plugin_id = ? AND name = ?", a.id, "shared").Scan(&ciphertext)
		if err != nil {
			t.Fatal(err)
		}
		assertNoSecretValue(t, ciphertext, value)
		for _, target := range []struct{ id, name string }{{b.id, "shared"}, {a.id, "other_name"}} {
			result, err := db.ExecContext(t.Context(), "UPDATE secrets SET ciphertext = ? WHERE plugin_id = ? AND name = ?", ciphertext, target.id, target.name)
			if err != nil {
				t.Fatal(err)
			}
			if changed, err := result.RowsAffected(); err != nil || changed != 1 {
				t.Fatalf("应替换一条密文，实际修改 %d 条，错误 %v", changed, err)
			}
		}
	})
	if t.Failed() {
		return
	}

	var logs bytes.Buffer
	t.Cleanup(func() {
		assertNoSecretValue(t, logs.Bytes(), value)
	})
	startSecrets(t, dir, slog.New(slog.NewTextHandler(&logs, nil)), a, b)
	assertSecretValue(t, a.client, t.Context(), "shared", value)
	for _, target := range []struct {
		p    *consumer
		name string
	}{{b, "shared"}, {a, "other_name"}} {
		response, err := target.p.client.GetSecret(t.Context(), &secretsv1.GetSecretRequest{Name: target.name})
		assertSecretError(t, err, codes.Internal, "INTERNAL_ERROR")
		assertNoSecretValue(t, []byte(err.Error()), value)
		if len(response.GetValue()) != 0 {
			t.Fatal("解密失败时返回了密钥值")
		}
	}
}

func createSecret(t *testing.T, client secretsv1.SecretServiceClient, name string, value []byte) {
	t.Helper()
	if _, err := client.CreateSecret(t.Context(), &secretsv1.CreateSecretRequest{Name: name, Value: value}); err != nil {
		t.Fatalf("保存密钥 %q 失败：%v", name, err)
	}
}

func assertSecretValue(t *testing.T, client secretsv1.SecretServiceClient, ctx context.Context, name string, want []byte) {
	t.Helper()
	response, err := client.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: name})
	if err != nil {
		t.Fatalf("读取密钥 %q 失败：%v", name, err)
	}
	if !bytes.Equal(response.GetValue(), want) {
		t.Errorf("密钥 %q 读回的值与写入的值不一致", name)
	}
}

func assertSecretError(t *testing.T, err error, code codes.Code, errorCode string) {
	t.Helper()
	appErr, ok := errs.FromGRPC(err)
	if !ok || appErr.GRPCCode != code || appErr.Code != errorCode {
		t.Fatalf("预期 gRPC 状态 %s 和业务错误 %s", code, errorCode)
	}
}

func assertSecretNames(t *testing.T, client secretsv1.SecretServiceClient, want ...string) *secretsv1.ListSecretsResponse {
	t.Helper()
	response, err := client.ListSecrets(t.Context(), &secretsv1.ListSecretsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(response.GetNames(), want) {
		t.Errorf("列表的名称与预期的 %q 不符", want)
	}
	return response
}

func assertNoSecretValue(t *testing.T, data []byte, values ...[]byte) {
	t.Helper()
	for _, value := range values {
		if bytes.Contains(data, value) || bytes.Contains(data, []byte(base64.StdEncoding.EncodeToString(value))) {
			t.Error("输出中出现了密钥值")
		}
	}
}
