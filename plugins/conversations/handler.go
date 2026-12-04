package conversations

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
)

const (
	conversationsPath       = "/api/conversations"
	assetPrefix             = "/plugins/conversations/assets/"
	maxQuestionRequestBytes = 64 << 10
	defaultPageSize         = 20
	maxPageSize             = 100
)

type handler struct{ service *service }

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
	if r.URL.Path == conversationsPath {
		return h.serveCollection(w, r)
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
	case !hasAction:
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			return errMethodNotAllowed
		}
		result, err := h.service.getConversation(r.Context(), current)
		return writeData(w, http.StatusOK, result, err)
	case action == "ask":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			return errMethodNotAllowed
		}
		var request conversationsv1.AskRequest
		if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxQuestionRequestBytes), &request); err != nil {
			return errInvalidJSON
		}
		if strings.TrimSpace(request.GetText()) == "" {
			return errInvalidQuestion
		}
		runID, err := h.service.ask(r.Context(), current, conversationsv1.QuestionType_QUESTION_TYPE_NORMAL, request.GetText(), request.GetThinkingLevel())
		return writeData(w, http.StatusAccepted, &conversationsv1.AskResponse{
			RunId: runID, EventsUrl: conversationsPath + "/" + id + "/events",
		}, err)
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
		runID, err := h.service.ask(r.Context(), current, conversationsv1.QuestionType_QUESTION_TYPE_CONTINUE, "", request.GetThinkingLevel())
		return writeData(w, http.StatusAccepted, &conversationsv1.ContinueResponse{
			RunId: runID, EventsUrl: conversationsPath + "/" + id + "/events",
		}, err)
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

func (h *handler) serveCollection(w http.ResponseWriter, r *http.Request) error {
	switch r.Method {
	case http.MethodPost:
		conversation, err := h.service.createConversation(r.Context())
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

func (h *handler) serveEvents(w http.ResponseWriter, r *http.Request, current *session) error {
	events := make(chan sessionEvent, subscriberCapacity)
	current.mu.Lock()
	if current.subscribers == nil {
		current.subscribers = make(map[chan sessionEvent]struct{})
	}
	current.subscribers[events] = struct{}{}
	current.mu.Unlock()
	defer func() {
		current.mu.Lock()
		delete(current.subscribers, events)
		current.mu.Unlock()
	}()

	stream, err := httpx.NewSSEWriter(w, r)
	if errors.Is(err, httpx.ErrSSEHead) {
		return nil
	}
	if err != nil {
		return err
	}
	defer stream.Close()
	for {
		select {
		case <-stream.Context().Done():
			return context.Cause(stream.Context())
		case <-h.service.ctx.Done():
			return nil
		case event, open := <-events:
			if !open {
				return errors.New("会话事件流客户端读取过慢")
			}
			record := event.record
			if run := record.GetRun(); run.GetItemCompleted().GetProviderData() != nil || run.GetItemStarted().GetProviderData() != nil {
				// 广播记录由订阅者共享，专有数据留给会话日志和模型回放。
				record = proto.CloneOf(record)
				if completed := record.GetRun().GetItemCompleted(); completed != nil {
					completed.ProviderData = nil
				} else {
					record.GetRun().GetItemStarted().ProviderData = nil
				}
			}
			if err := stream.WriteEvent(event.id, record.GetType(), record); err != nil {
				return err
			}
		}
	}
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
