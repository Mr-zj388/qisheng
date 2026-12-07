package projects

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	projectsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/projects/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/google/uuid"
)

type handler struct {
	projectsv1.UnimplementedProjectServiceServer
	db *sqlite.DB
}

func (h *handler) CreateProject(ctx context.Context, req *projectsv1.CreateProjectRequest) (*projectsv1.CreateProjectResponse, error) {
	directory := req.GetDirectory()
	if !filepath.IsAbs(directory) {
		return nil, errAbsoluteDirectory
	}
	directory = filepath.Clean(directory)
	info, err := statLocalDirectory(directory)
	switch {
	case errors.Is(err, errLocalDirectory):
		return nil, err
	case errors.Is(err, fs.ErrNotExist):
		return nil, errMissingDirectory
	case err != nil:
		return nil, errUnreadablePath
	case !info.IsDir():
		return nil, errNotDirectory
	}
	key := directory
	if runtime.GOOS == "windows" {
		key = strings.ToUpper(directory)
	}
	name := filepath.Base(directory)
	if filepath.Dir(directory) == directory {
		name = directory
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("生成项目 ID: %w", err)
	}
	project, created, err := createProject(ctx, h.db, key, &projectsv1.Project{Id: id.String(), Name: name, Directory: directory})
	if err != nil {
		return nil, err
	}
	return &projectsv1.CreateProjectResponse{Project: project, Created: created}, nil
}

func (h *handler) ListProjects(ctx context.Context, _ *projectsv1.ListProjectsRequest) (*projectsv1.ListProjectsResponse, error) {
	projects, err := listProjects(ctx, h.db.Read)
	if err != nil {
		return nil, err
	}
	return &projectsv1.ListProjectsResponse{Projects: projects}, nil
}

func (h *handler) GetProject(ctx context.Context, req *projectsv1.GetProjectRequest) (*projectsv1.GetProjectResponse, error) {
	id, err := parseProjectID(req.GetProjectId())
	if err != nil {
		return nil, err
	}
	project, err := getProject(ctx, h.db, id)
	if err != nil {
		return nil, err
	}
	return &projectsv1.GetProjectResponse{Project: project}, nil
}

func (h *handler) RenameProject(ctx context.Context, req *projectsv1.RenameProjectRequest) (*projectsv1.RenameProjectResponse, error) {
	id, err := parseProjectID(req.GetProjectId())
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.GetName())
	if name == "" || strings.ContainsAny(name, "\r\n\x00") {
		return nil, errInvalidName
	}
	project, err := renameProject(ctx, h.db, id, name)
	if err != nil {
		return nil, err
	}
	return &projectsv1.RenameProjectResponse{Project: project}, nil
}

func (h *handler) MoveProject(ctx context.Context, req *projectsv1.MoveProjectRequest) (*projectsv1.MoveProjectResponse, error) {
	id, err := parseProjectID(req.GetProjectId())
	if err != nil {
		return nil, err
	}
	before := req.GetBeforeProjectId()
	if before != "" {
		before, err = parseProjectID(before)
		if err != nil {
			return nil, err
		}
	}
	if err := moveProject(ctx, h.db, id, before); err != nil {
		return nil, err
	}
	return &projectsv1.MoveProjectResponse{}, nil
}

func (h *handler) RemoveProject(ctx context.Context, req *projectsv1.RemoveProjectRequest) (*projectsv1.RemoveProjectResponse, error) {
	id, err := parseProjectID(req.GetProjectId())
	if err != nil {
		return nil, err
	}
	removedAt := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	if err := removeProject(ctx, h.db, id, removedAt); err != nil {
		return nil, err
	}
	return &projectsv1.RemoveProjectResponse{}, nil
}

func parseProjectID(value string) (string, error) {
	id, err := uuid.Parse(value)
	if err != nil {
		return "", errInvalidProjectID
	}
	return id.String(), nil
}
