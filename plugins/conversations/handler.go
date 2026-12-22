package conversations

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	desktopv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/desktop/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	conversationsPath       = "/api/conversations"
	assetPrefix             = "/plugins/conversations/assets/"
	maxQuestionRequestBytes = 64 << 10
	defaultPageSize         = 20
	maxPageSize             = 100
)

type handler struct {
	service *service
	dialogs desktopv1.DialogServiceClient
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	err := h.serveHTTP(w, r)
	if err == nil || r.Context().Err() != nil {
		return
	}
	if _, ok := errs.FromGRPC(err); !ok {
		h.service.logger.ErrorContext(r.Context(), "处理会话请求失败", "request_id", httpx.RequestID(r.Context()), "error", err)
	}
	if err := httpx.WriteError(w, r, err); err != nil {
		h.service.logger.DebugContext(r.Context(), "写入会话错误响应失败", "error", err)
	}
}

func (h *handler) serveHTTP(w http.ResponseWriter, r *http.Request) error {
	if sdk.CallerID(r.Context()) != "server" || sdk.Requester(r.Context()).GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER {
		return errForbidden
	}
	if name, ok := strings.CutPrefix(r.URL.Path, assetPrefix); ok {
		return serveAsset(w, r, name)
	}
	if path, ok := strings.CutPrefix(r.URL.Path, controlPrefix); ok {
		return h.controlHTTP(w, r, path)
	}
	if r.URL.Path == conversationsPath {
		return h.serveCollection(w, r)
	}
	if r.URL.Path == projectsPath || strings.HasPrefix(r.URL.Path, projectsPath+"/") {
		return h.serveProjects(w, r)
	}
	if r.URL.Path == conversationsPath+"/events" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			return errMethodNotAllowed
		}
		return h.serveListEvents(w, r)
	}
	if r.URL.Path == conversationsPath+"/models" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			return errMethodNotAllowed
		}
		result, err := h.service.listModels(r.Context())
		return writeData(w, http.StatusOK, result, err)
	}
	path, ok := strings.CutPrefix(r.URL.Path, conversationsPath+"/")
	if !ok {
		return errNotFound
	}
	id, action, hasAction := strings.Cut(path, "/")
	current, err := h.service.findSession(id)
	if err != nil {
		return err
	}
	runPath, hasRun := strings.CutPrefix(action, "runs/")
	stopID, hasStop := strings.CutSuffix(runPath, "/stop")
	switch {
	case hasRun && strings.HasSuffix(runPath, "/spill"):
		if r.Method != http.MethodGet {
			return errMethodNotAllowed
		}
		runID, callID, ok := strings.Cut(strings.TrimSuffix(runPath, "/spill"), "/tools/")
		if !ok {
			return errNotFound
		}
		return h.readSpill(r.Context(), current, runID, callID, func(data []byte) error {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, err := w.Write(data)
			return err
		})
	case !hasAction:
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			result, err := h.service.getConversation(r.Context(), current)
			return writeData(w, http.StatusOK, result, err)
		case http.MethodPatch:
			return h.serveRename(w, r, current)
		case http.MethodDelete:
			return writeData(w, http.StatusOK, nil, h.service.setArchived(r.Context(), current, true))
		default:
			w.Header().Set("Allow", "GET, HEAD, PATCH, DELETE")
			return errMethodNotAllowed
		}
	case action == "restore":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			return errMethodNotAllowed
		}
		return writeData(w, http.StatusOK, nil, h.service.setArchived(r.Context(), current, false))
	case action == "export":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			return errMethodNotAllowed
		}
		return serveExport(w, r, current, id)
	case action == "ask" || action == "edit" || action == "regenerate":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			return errMethodNotAllowed
		}
		return h.serveQuestion(w, r, current, id, action)
	case action == "continue":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			return errMethodNotAllowed
		}
		var request conversationsv1.ContinueRequest
		if r.Body != http.NoBody {
			if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxQuestionRequestBytes), &request); err != nil {
				return errInvalidJSON
			}
		}
		runID, err := h.service.ask(r.Context(), current, runInput{
			kind:          conversationsv1.QuestionType_QUESTION_TYPE_CONTINUE,
			thinkingLevel: request.GetThinkingLevel(), viewRevision: request.GetViewRevision(),
		})
		return writeData(w, http.StatusAccepted, &conversationsv1.ContinueResponse{
			RunId: runID, EventsUrl: conversationsPath + "/" + id + "/events",
		}, err)
	case action == "compact":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			return errMethodNotAllowed
		}
		var request conversationsv1.CompactRequest
		if r.Body != http.NoBody {
			if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxQuestionRequestBytes), &request); err != nil {
				return errInvalidJSON
			}
		}
		runID, err := h.service.compact(r.Context(), current, &request)
		return writeData(w, http.StatusAccepted, &conversationsv1.CompactResponse{
			RunId: runID, EventsUrl: conversationsPath + "/" + id + "/events",
		}, err)
	case action == "branch" || action == "model":
		if r.Method != http.MethodPut {
			w.Header().Set("Allow", "PUT")
			return errMethodNotAllowed
		}
		body := http.MaxBytesReader(w, r.Body, maxQuestionRequestBytes)
		if action == "branch" {
			var request conversationsv1.SwitchBranchRequest
			if err := httpx.DecodeJSON(body, &request); err != nil {
				return errInvalidJSON
			}
			return writeData(w, http.StatusOK, nil, h.service.switchBranch(r.Context(), current, &request))
		}
		var request conversationsv1.SetModelRequest
		if err := httpx.DecodeJSON(body, &request); err != nil {
			return errInvalidJSON
		}
		return writeData(w, http.StatusOK, nil, h.service.setModel(r.Context(), current, &request))
	case hasRun && hasStop:
		runID, err := uuid.Parse(stopID)
		if err != nil {
			return errNotFound
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			return errMethodNotAllowed
		}
		return writeData(w, http.StatusOK, nil, h.service.stopRun(r.Context(), current, runID.String()))
	case action == "events":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			return errMethodNotAllowed
		}
		return h.serveEvents(w, r, current)
	default:
		return errNotFound
	}
}

func (h *handler) serveQuestion(w http.ResponseWriter, r *http.Request, current *session, id, action string) error {
	body := http.MaxBytesReader(w, r.Body, maxQuestionRequestBytes)
	var input runInput
	switch action {
	case "ask":
		var request conversationsv1.AskRequest
		if err := httpx.DecodeJSON(body, &request); err != nil {
			return errInvalidJSON
		}
		input = runInput{kind: conversationsv1.QuestionType_QUESTION_TYPE_NORMAL,
			text: request.GetText(), thinkingLevel: request.GetThinkingLevel(), viewRevision: request.GetViewRevision()}
	case "edit":
		var request conversationsv1.EditQuestionRequest
		if err := httpx.DecodeJSON(body, &request); err != nil {
			return errInvalidJSON
		}
		input = runInput{kind: conversationsv1.QuestionType_QUESTION_TYPE_EDIT, itemID: request.GetItemId(),
			text: request.GetText(), thinkingLevel: request.GetThinkingLevel(), viewRevision: request.GetViewRevision()}
	case "regenerate":
		var request conversationsv1.RegenerateRequest
		if err := httpx.DecodeJSON(body, &request); err != nil {
			return errInvalidJSON
		}
		if (request.GetItemId() == "") == (request.GetRunId() == "") {
			return errInvalidRegenerate
		}
		input = runInput{regenerate: true, itemID: request.GetItemId(), targetRunID: request.GetRunId(),
			thinkingLevel: request.GetThinkingLevel(), viewRevision: request.GetViewRevision()}
	}
	if !input.regenerate && strings.TrimSpace(input.text) == "" {
		return errInvalidQuestion
	}
	runID, err := h.service.ask(r.Context(), current, input)
	return writeData(w, http.StatusAccepted, &conversationsv1.AskResponse{
		RunId: runID, EventsUrl: conversationsPath + "/" + id + "/events",
	}, err)
}

func (h *handler) serveCollection(w http.ResponseWriter, r *http.Request) error {
	switch r.Method {
	case http.MethodPost:
		var request conversationsv1.CreateConversationRequest
		// 旧客户端没有请求正文，隧道也可能用一个空流表示。
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxQuestionRequestBytes))
		if err != nil || (len(body) != 0 && protojson.Unmarshal(body, &request) != nil) {
			return errInvalidJSON
		}
		conversation, err := h.service.createConversation(r.Context(), request.GetProjectId())
		if err == nil {
			w.Header().Set("Location", conversationsPath+"/"+conversation.GetMetadata().GetId())
		}
		return writeData(w, http.StatusCreated, &conversationsv1.CreateConversationResponse{Conversation: conversation}, err)
	case http.MethodGet, http.MethodHead:
		result, err := h.listConversations(r.Context(), r.URL.Query().Get("cursor"), r.URL.Query().Get("limit"))
		return writeData(w, http.StatusOK, result, err)
	default:
		w.Header().Set("Allow", "GET, HEAD, POST")
		return errMethodNotAllowed
	}
}

func (h *handler) listConversations(ctx context.Context, cursorValue, limitValue string) (*conversationsv1.ListConversationsResponse, error) {
	var cursor listCursor
	limit := defaultPageSize
	if limitValue != "" {
		parsed, err := strconv.Atoi(limitValue)
		if err != nil || parsed < 1 || parsed > maxPageSize {
			return nil, errInvalidPagination
		}
		limit = parsed
	}
	if cursorValue != "" {
		data, err := base64.RawURLEncoding.DecodeString(cursorValue)
		if err != nil || json.Unmarshal(data, &cursor) != nil {
			return nil, errInvalidPagination
		}
		if _, err := time.Parse(logTimeFormat, cursor.At); err != nil {
			return nil, errInvalidPagination
		}
		if _, err := uuid.Parse(cursor.ID); err != nil {
			return nil, errInvalidPagination
		}
	}
	items, err := findConversations(ctx, h.service.db, cursor, limit+1)
	if err != nil {
		return nil, err
	}
	result := &conversationsv1.ListConversationsResponse{Items: items}
	if len(items) > limit {
		last := items[limit-1]
		pointer, err := json.Marshal(listCursor{At: last.GetUpdatedAt(), ID: last.GetMetadata().GetId()})
		if err != nil {
			return nil, err
		}
		result.Items = items[:limit]
		result.NextCursor = base64.RawURLEncoding.EncodeToString(pointer)
	}
	return result, nil
}

func writeData(w http.ResponseWriter, code int, data proto.Message, err error) error {
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return httpx.WriteJSON(w, code, data)
}

func serveAsset(w http.ResponseWriter, r *http.Request, name string) error {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		return errMethodNotAllowed
	}
	if !fs.ValidPath(name) || name == "." || strings.Contains(name, "/") {
		return errNotFound
	}
	data, err := site.ReadFile("site/dist/assets/" + name)
	if errors.Is(err, fs.ErrNotExist) {
		return errNotFound
	}
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
	return nil
}
