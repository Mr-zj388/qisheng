package projects_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Mr-zj388/qisheng/plugins/projects"
	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	projectsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/projects/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"projects": func(json.RawMessage) (sdk.Plugin, error) { return projects.New("0.0.0"), nil },
	})
}

type projectCaller struct {
	client projectsv1.ProjectServiceClient
}

func (*projectCaller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "projectcaller", Version: "0.0.0",
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: projectsv1.ProjectService_ServiceDesc.ServiceName}},
	}
}

func (c *projectCaller) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(projectsv1.ProjectService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	c.client = projectsv1.NewProjectServiceClient(conn)
	return nil
}

func TestProjectRegistrationAndSidebarOrder(t *testing.T) {
	caller := &projectCaller{}
	options := plugintest.Options{CriticalPluginIDs: []string{"projects", "storage", "projectcaller"}}
	if err := plugintest.Start(t, options, plugintest.NewStorage(t.TempDir()), plugintest.WithHelper("projects", nil), caller); err != nil {
		t.Fatal(err)
	}
	ctx, client := t.Context(), caller.client
	firstDir, secondDir := t.TempDir(), t.TempDir()
	first, err := client.CreateProject(ctx, &projectsv1.CreateProjectRequest{Directory: firstDir})
	id := first.GetProject().GetId()
	if err != nil || !first.GetCreated() || id == "" || first.GetProject().GetDirectory() != firstDir ||
		first.GetProject().GetName() != filepath.Base(firstDir) {
		t.Fatalf("登记项目：%v，%v", first, err)
	}
	again, err := client.CreateProject(ctx, &projectsv1.CreateProjectRequest{Directory: firstDir})
	if err != nil || again.GetCreated() || again.GetProject().GetId() != id {
		t.Fatalf("重复登记应返回原有项目：%v，%v", again, err)
	}
	second, err := client.CreateProject(ctx, &projectsv1.CreateProjectRequest{Directory: secondDir})
	secondID := second.GetProject().GetId()
	if err != nil || !second.GetCreated() || secondID == "" || secondID == id {
		t.Fatalf("登记第二个项目：%v，%v", second, err)
	}
	if _, err := client.RenameProject(ctx, &projectsv1.RenameProjectRequest{ProjectId: id, Name: "新名称"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.MoveProject(ctx, &projectsv1.MoveProjectRequest{ProjectId: secondID, BeforeProjectId: id}); err != nil {
		t.Fatal(err)
	}
	list, err := client.ListProjects(ctx, &projectsv1.ListProjectsRequest{})
	items := list.GetProjects()
	if err != nil || len(items) != 2 || items[0].GetId() != secondID || items[1].GetId() != id || items[1].GetName() != "新名称" {
		t.Fatalf("侧栏应保留新顺序和名称：%v，%v", list, err)
	}
	remove := &projectsv1.RemoveProjectRequest{ProjectId: id}
	for range 2 {
		if _, err := client.RemoveProject(ctx, remove); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.GetProject(ctx, &projectsv1.GetProjectRequest{ProjectId: id}); status.Code(err) != codes.NotFound {
		t.Fatalf("已移除的项目应无法读取：%v", err)
	}
	if info, err := os.Stat(firstDir); err != nil || !info.IsDir() {
		t.Fatalf("移除项目应保留本地目录：%v", err)
	}
}
