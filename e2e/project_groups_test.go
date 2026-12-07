//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/testpath"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestConsoleProjectGroupsAfterIndexRebuild(t *testing.T) {
	const projectsAPI = conversationsAPI + "/projects"
	root := testpath.TempDir(t)
	dataDir := filepath.Join(root, "data")
	activeDir := filepath.Join(root, "保留项目")
	removedDir := filepath.Join(root, "移除项目")
	for _, dir := range []string{activeDir, removedDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	marker := filepath.Join(removedDir, "保留文件.txt")
	if err := os.WriteFile(marker, []byte("保留"), 0o600); err != nil {
		t.Fatal(err)
	}
	var projectsBefore conversationsv1.ListSidebarProjectsResponse
	var listBefore conversationsv1.ListConversationsResponse

	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(projectsAPI, http.StatusOK)
		status, body := api.send(http.MethodPost, projectsAPI+"/pick-directory", "")
		if status != http.StatusForbidden || !bytes.Contains(body, []byte("DESKTOP_CLIENT_REQUIRED")) {
			t.Fatalf("浏览器不能打开文件夹选择框：HTTP %d，%s", status, body)
		}
		for _, invalid := range []struct{ path, code, message string }{
			{"relative", "PROJECT_DIRECTORY_NOT_ABSOLUTE", "绝对路径"},
			{filepath.Join(root, "不存在"), "PROJECT_DIRECTORY_NOT_FOUND", "目录不存在"},
			{marker, "PROJECT_PATH_NOT_DIRECTORY", "不是文件夹"},
		} {
			body, err := json.Marshal(map[string]string{"directory": invalid.path})
			if err != nil {
				t.Fatal(err)
			}
			status, response := api.send(http.MethodPost, projectsAPI, string(body))
			if status != http.StatusUnprocessableEntity || !bytes.Contains(response, []byte(invalid.code)) ||
				!bytes.Contains(response, []byte(invalid.message)) {
				t.Fatalf("应说明拒绝路径的原因：HTTP %d，%s", status, response)
			}
		}
		register := func(directory string, status int) *conversationsv1.SidebarProject {
			t.Helper()
			body, err := json.Marshal(map[string]string{"directory": directory})
			if err != nil {
				t.Fatal(err)
			}
			var response conversationsv1.SidebarProjectResponse
			api.json(http.MethodPost, projectsAPI, string(body), status, &response)
			return response.GetProject()
		}
		active := register(activeDir, http.StatusCreated)
		if duplicate := register(activeDir+string(filepath.Separator)+".", http.StatusOK); !proto.Equal(active, duplicate) {
			t.Fatalf("重复登记返回的项目不同：%v，%v", active, duplicate)
		}
		removed := register(removedDir, http.StatusCreated)
		create := func(project *conversationsv1.SidebarProject) string {
			t.Helper()
			var result conversationsv1.CreateConversationResponse
			api.json(http.MethodPost, conversationsAPI, `{"projectId":"`+project.GetId()+`"}`, http.StatusCreated, &result)
			metadata := result.GetConversation().GetMetadata()
			log, err := os.ReadFile(conversationLogPath(t, dataDir, metadata.GetId()))
			var record conversationsv1.ConversationEvent
			first, _, _ := bytes.Cut(log, []byte("\n"))
			if err != nil || protojson.Unmarshal(first, &record) != nil ||
				metadata.GetType() != conversationsv1.ConversationType_CONVERSATION_TYPE_PROJECT ||
				metadata.GetProjectId() != project.GetId() || metadata.GetProjectDirectory() != project.GetDirectory() ||
				!proto.Equal(metadata, record.GetMetadata()) {
				t.Fatalf("项目会话的元信息未保存到 JSONL 首行：%v，%s，%v", metadata, first, err)
			}
			return metadata.GetId()
		}
		activeID, removedID := create(active), create(removed)
		generalID := strings.TrimPrefix(api.create(), conversationsAPI+"/")

		api.json(http.MethodDelete, projectsAPI+"/"+removed.GetId(), "", http.StatusOK, nil)
		api.json(http.MethodGet, projectsAPI+"/"+removed.GetId(), "", http.StatusNotFound, nil)
		api.json(http.MethodPost, conversationsAPI, `{"projectId":"`+removed.GetId()+`"}`, http.StatusNotFound, nil)
		api.json(http.MethodGet, conversationsAPI+"/"+removedID, "", http.StatusOK, nil)
		contents, err := os.ReadFile(marker)
		if err != nil || string(contents) != "保留" {
			t.Fatalf("移除项目后目录和文件应保留：%s，%v", contents, err)
		}
		readded := register(removedDir, http.StatusCreated)
		if readded.GetId() == removed.GetId() || readded.GetId() == "" {
			t.Fatalf("再次登记应获得新项目：%v", readded)
		}

		api.json(http.MethodGet, projectsAPI, "", http.StatusOK, &projectsBefore)
		api.json(http.MethodGet, conversationsAPI, "", http.StatusOK, &listBefore)
		if projectsBefore.GetCanPickDirectory() || len(projectsBefore.GetProjects()) != 2 ||
			projectsBefore.GetProjects()[0].GetId() != readded.GetId() ||
			projectsBefore.GetProjects()[1].GetId() != active.GetId() ||
			len(listBefore.GetItems()) != 3 {
			t.Fatalf("重建前的项目或会话列表不符：%v，%v", &projectsBefore, &listBefore)
		}
		want := map[string]string{activeID: active.GetId(), removedID: removed.GetId(), generalID: ""}
		for _, item := range listBefore.GetItems() {
			metadata := item.GetMetadata()
			if projectID, ok := want[metadata.GetId()]; !ok || projectID != metadata.GetProjectId() {
				t.Fatalf("会话归属不符：%v", metadata)
			}
		}
	})

	if err := os.Remove(filepath.Join(dataDir, "plugins", "conversations", "conversations.db")); err != nil {
		t.Fatal(err)
	}
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(projectsAPI, http.StatusOK)
		var projectsAfter conversationsv1.ListSidebarProjectsResponse
		var listAfter conversationsv1.ListConversationsResponse
		api.json(http.MethodGet, projectsAPI, "", http.StatusOK, &projectsAfter)
		api.json(http.MethodGet, conversationsAPI, "", http.StatusOK, &listAfter)
		if !proto.Equal(&projectsBefore, &projectsAfter) || !proto.Equal(&listBefore, &listAfter) {
			t.Fatalf("重建后分组依据变化：%v，%v", &projectsAfter, &listAfter)
		}
	})
}
