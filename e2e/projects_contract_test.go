//go:build e2e

package e2e

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/plugins/projects"
	"github.com/Mr-zj388/qisheng/plugins/storage"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	projectsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/projects/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
)

type projectClient struct {
	projectsv1.ProjectServiceClient
}

func (*projectClient) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "projectprobe", Dependencies: []*kernelv1.ServiceDependency{
		{ServiceName: projectsv1.ProjectService_ServiceDesc.ServiceName},
	}}
}

func (p *projectClient) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(projectsv1.ProjectService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	p.ProjectServiceClient = projectsv1.NewProjectServiceClient(conn)
	return nil
}

func TestProjectService(t *testing.T) {
	client := &projectClient{}
	options := plugintest.Options{
		CriticalPluginIDs: []string{"storage", "projects", "projectprobe"},
		ProfileConfig:     storageConfig(t, t.TempDir()),
	}
	if err := plugintest.Start(t, options, storage.New("test"), projects.New("test"), client); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	root := t.TempDir()
	file := filepath.Join(root, "说明.txt")
	if err := os.WriteFile(file, []byte("保留"), 0o600); err != nil {
		t.Fatal(err)
	}
	for path, code := range map[string]string{
		"relative": "PROJECT_DIRECTORY_NOT_ABSOLUTE",
		filepath.Join(root, "不存在的目录"): "PROJECT_DIRECTORY_NOT_FOUND",
		file: "PROJECT_PATH_NOT_DIRECTORY",
	} {
		_, err := client.CreateProject(ctx, &projectsv1.CreateProjectRequest{Directory: path})
		assertProjectError(t, err, code)
	}
	if runtime.GOOS == "windows" {
		// 缺少主机名的 UNC 长路径可以验证契约错误，无需联系任何网络共享。
		_, err := client.CreateProject(ctx, &projectsv1.CreateProjectRequest{Directory: "\\\\?\\UNC\\"})
		assertProjectError(t, err, "PROJECT_DIRECTORY_NOT_LOCAL")
	}

	dir := filepath.Join(root, "Example")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	alternative := dir + string(filepath.Separator) + "."
	if runtime.GOOS == "windows" {
		alternative = strings.ToLower(alternative)
	}
	type registration struct {
		*projectsv1.CreateProjectResponse
		err error
	}
	results := make(chan registration, 2)
	for _, path := range []string{dir, alternative} {
		go func() {
			result, err := client.CreateProject(ctx, &projectsv1.CreateProjectRequest{Directory: path})
			results <- registration{result, err}
		}()
	}
	first, duplicate := <-results, <-results
	if first.err != nil || duplicate.err != nil || first.GetCreated() == duplicate.GetCreated() ||
		first.GetProject().GetId() == "" || first.GetProject().GetId() != duplicate.GetProject().GetId() ||
		!strings.EqualFold(first.GetProject().GetName(), "Example") ||
		!strings.EqualFold(first.GetProject().GetDirectory(), dir) {
		t.Fatalf("并发登记应只创建一个项目并返回同一个 ID：%v，%v", first, duplicate)
	}
	id := first.GetProject().GetId()
	second, err := client.CreateProject(ctx, &projectsv1.CreateProjectRequest{Directory: root})
	if err != nil {
		t.Fatal(err)
	}
	secondID := second.GetProject().GetId()
	assertProjectOrder(t, client, secondID, id)
	renamed, err := client.RenameProject(ctx, &projectsv1.RenameProjectRequest{ProjectId: id, Name: "  示例项目  "})
	if err != nil || renamed.GetProject().GetName() != "示例项目" {
		t.Fatalf("改名失败：%v，%v", renamed, err)
	}
	_, err = client.RenameProject(ctx, &projectsv1.RenameProjectRequest{ProjectId: id, Name: " "})
	assertProjectError(t, err, "INVALID_PROJECT_NAME")
	if _, err := client.MoveProject(ctx, &projectsv1.MoveProjectRequest{ProjectId: id, BeforeProjectId: secondID}); err != nil {
		t.Fatal(err)
	}
	assertProjectOrder(t, client, id, secondID)
	if _, err := client.MoveProject(ctx, &projectsv1.MoveProjectRequest{ProjectId: id}); err != nil {
		t.Fatal(err)
	}
	assertProjectOrder(t, client, secondID, id)

	for range 2 {
		if _, err := client.RemoveProject(ctx, &projectsv1.RemoveProjectRequest{ProjectId: id}); err != nil {
			t.Fatal(err)
		}
	}
	_, err = client.GetProject(ctx, &projectsv1.GetProjectRequest{ProjectId: id})
	assertProjectError(t, err, "PROJECT_NOT_FOUND")
	assertProjectOrder(t, client, secondID)

	again, err := client.CreateProject(ctx, &projectsv1.CreateProjectRequest{Directory: dir})
	if err != nil || !again.GetCreated() || again.GetProject().GetId() == id || again.GetProject().GetName() != "Example" {
		t.Fatalf("再次登记应生成一个新项目：%v，%v", again, err)
	}
	if err := os.Rename(dir, filepath.Join(root, "moved")); err != nil {
		t.Fatal(err)
	}
	kept, err := client.GetProject(ctx, &projectsv1.GetProjectRequest{ProjectId: again.GetProject().GetId()})
	if err != nil || kept.GetProject().GetDirectory() != dir {
		t.Fatalf("用户移动目录后原登记应仍可读取：%v，%v", kept, err)
	}
}

func assertProjectError(t *testing.T, err error, code string) {
	t.Helper()
	if result, ok := errs.FromGRPC(err); !ok || result.Code != code {
		t.Fatalf("预期错误 %s，实际 %v", code, err)
	}
}

func assertProjectOrder(t *testing.T, client projectsv1.ProjectServiceClient, want ...string) {
	t.Helper()
	result, err := client.ListProjects(t.Context(), &projectsv1.ListProjectsRequest{})
	var ids []string
	for _, project := range result.GetProjects() {
		ids = append(ids, project.GetId())
	}
	if err != nil || !slices.Equal(ids, want) {
		t.Fatalf("项目顺序 %v，预期 %v：%v", ids, want, err)
	}
}
