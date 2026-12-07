package conversations

import (
	"context"
	"net/http"
	"strings"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	desktopv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/desktop/v1"
	projectsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/projects/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const projectsPath = conversationsPath + "/projects"

func (h *handler) serveProjects(w http.ResponseWriter, r *http.Request) error {
	if r.URL.Path == projectsPath {
		return h.serveProjectCollection(w, r)
	}
	path := strings.TrimPrefix(r.URL.Path, projectsPath+"/")
	if path == "pick-directory" {
		return h.pickProjectDirectory(w, r)
	}
	id, action, hasAction := strings.Cut(path, "/")
	ctx := r.Context()
	if hasAction {
		if action != "move" {
			return errNotFound
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			return errMethodNotAllowed
		}
		var req conversationsv1.MoveSidebarProjectRequest
		if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxQuestionRequestBytes), &req); err != nil {
			return errInvalidJSON
		}
		_, err := h.service.projects.MoveProject(ctx, &projectsv1.MoveProjectRequest{
			ProjectId: id, BeforeProjectId: req.GetBeforeProjectId(),
		})
		h.publishProjectsChange(err)
		return writeData(w, http.StatusOK, nil, err)
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		result, err := h.service.projects.GetProject(ctx, &projectsv1.GetProjectRequest{ProjectId: id})
		return writeData(w, http.StatusOK, &conversationsv1.SidebarProjectResponse{Project: sidebarProject(result.GetProject())}, err)
	case http.MethodPatch:
		var req conversationsv1.RenameSidebarProjectRequest
		if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxQuestionRequestBytes), &req); err != nil {
			return errInvalidJSON
		}
		result, err := h.service.projects.RenameProject(ctx, &projectsv1.RenameProjectRequest{ProjectId: id, Name: req.GetName()})
		h.publishProjectsChange(err)
		return writeData(w, http.StatusOK, &conversationsv1.SidebarProjectResponse{Project: sidebarProject(result.GetProject())}, err)
	case http.MethodDelete:
		_, err := h.service.projects.RemoveProject(ctx, &projectsv1.RemoveProjectRequest{ProjectId: id})
		h.publishProjectsChange(err)
		return writeData(w, http.StatusOK, nil, err)
	default:
		w.Header().Set("Allow", "GET, HEAD, PATCH, DELETE")
		return errMethodNotAllowed
	}
}

func (h *handler) serveProjectCollection(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		result, err := h.service.projects.ListProjects(ctx, &projectsv1.ListProjectsRequest{})
		if err != nil {
			return err
		}
		canPickDirectory, err := h.canPickProjectDirectory(ctx)
		if err != nil {
			return err
		}
		response := &conversationsv1.ListSidebarProjectsResponse{CanPickDirectory: canPickDirectory}
		for _, project := range result.GetProjects() {
			response.Projects = append(response.Projects, sidebarProject(project))
		}
		return writeData(w, http.StatusOK, response, nil)
	case http.MethodPost:
		var req conversationsv1.CreateSidebarProjectRequest
		if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxQuestionRequestBytes), &req); err != nil {
			return errInvalidJSON
		}
		result, err := h.service.projects.CreateProject(ctx, &projectsv1.CreateProjectRequest{Directory: req.GetDirectory()})
		if err != nil {
			return err
		}
		project := sidebarProject(result.GetProject())
		code := http.StatusOK
		if result.GetCreated() {
			code = http.StatusCreated
			w.Header().Set("Location", projectsPath+"/"+project.GetId())
			h.publishProjectsChange(nil)
		}
		return writeData(w, code, &conversationsv1.SidebarProjectResponse{Project: project}, nil)
	default:
		w.Header().Set("Allow", "GET, HEAD, POST")
		return errMethodNotAllowed
	}
}

func (h *handler) canPickProjectDirectory(ctx context.Context) (bool, error) {
	if sdk.Requester(ctx).GetClient() != commonv1.ClientKind_CLIENT_KIND_DESKTOP {
		return false, nil
	}
	result, err := h.dialogs.GetDialogCapabilities(ctx, &desktopv1.GetDialogCapabilitiesRequest{})
	if status.Code(err) == codes.Unavailable {
		return false, nil
	}
	return result.GetCanPickDirectory(), err
}

func (h *handler) pickProjectDirectory(w http.ResponseWriter, r *http.Request) error {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		return errMethodNotAllowed
	}
	ctx := r.Context()
	if sdk.Requester(ctx).GetClient() != commonv1.ClientKind_CLIENT_KIND_DESKTOP {
		return errProjectPickerForbidden
	}
	result, err := h.dialogs.PickDirectory(ctx, &desktopv1.PickDirectoryRequest{})
	if status.Code(err) == codes.Unavailable {
		return errProjectPickerUnavailable
	}
	return writeData(w, http.StatusOK, &conversationsv1.PickProjectDirectoryResponse{Directory: result.GetDirectory()}, err)
}

func (h *handler) publishProjectsChange(err error) {
	if err == nil {
		h.service.listEvents.publish(&conversationsv1.ConversationListEvent{
			Type: conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_PROJECTS_CHANGED,
		})
	}
}

func sidebarProject(project *projectsv1.Project) *conversationsv1.SidebarProject {
	return &conversationsv1.SidebarProject{Id: project.GetId(), Name: project.GetName(), Directory: project.GetDirectory()}
}
