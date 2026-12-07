package models

import (
	"bytes"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
)

const (
	apiPrefix       = "/api/models/"
	assetPrefix     = "/plugins/models/assets/"
	maxRequestBytes = 64 << 10
)

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var err error
	switch {
	case sdk.CallerID(r.Context()) != "server" || sdk.Requester(r.Context()).GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER:
		err = errForbidden
	case strings.HasPrefix(r.URL.Path, assetPrefix):
		err = serveAsset(w, r)
	default:
		var data proto.Message
		var status int
		data, status, err = h.dispatch(w, r)
		if err == nil {
			w.Header().Set("Cache-Control", "no-store")
			err = httpx.WriteJSON(w, status, data)
		}
	}
	if err == nil || r.Context().Err() != nil {
		return
	}
	if _, ok := errs.FromGRPC(err); !ok {
		h.service.host.Logger().ErrorContext(r.Context(), "处理模型请求失败", "request_id", httpx.RequestID(r.Context()), "error", err)
	}
	if err := httpx.WriteError(w, r, err); err != nil {
		h.service.host.Logger().DebugContext(r.Context(), "写入模型错误响应失败", "error", err)
	}
}

func (h *handler) dispatch(w http.ResponseWriter, r *http.Request) (proto.Message, int, error) {
	path := strings.TrimPrefix(r.URL.EscapedPath(), apiPrefix)
	method := r.Method
	if method == http.MethodHead {
		method = http.MethodGet
	}
	ctx := r.Context()
	switch path {
	case "presets":
		if method != http.MethodGet {
			return nil, 0, methodNotAllowed(w, "GET, HEAD")
		}
		return catalog, http.StatusOK, nil
	case "default":
		switch method {
		case http.MethodGet:
			response, err := h.GetDefaultModel(ctx, &modelsv1.GetDefaultModelRequest{})
			if errors.Is(err, errModelRequired) {
				return &modelsv1.GetDefaultModelResponse{}, http.StatusOK, nil
			}
			return response, http.StatusOK, err
		case http.MethodPut:
			var request modelsv1.SetDefaultModelRequest
			if err := decodeRequest(w, r, &request); err != nil {
				return nil, 0, err
			}
			return nil, http.StatusOK, h.service.setDefaultModel(ctx, request.GetRef())
		default:
			return nil, 0, methodNotAllowed(w, "GET, HEAD, PUT")
		}
	case "providers":
		switch method {
		case http.MethodGet:
			cursor, limit, err := providerPage(r)
			if err != nil {
				return nil, 0, err
			}
			data, err := h.service.providerSettings(ctx, "", cursor, limit)
			return data, http.StatusOK, err
		case http.MethodPost:
			var request modelsv1.CreateProviderRequest
			if err := decodeRequest(w, r, &request); err != nil {
				return nil, 0, err
			}
			data, err := h.service.createProvider(ctx, &request)
			return data, http.StatusCreated, err
		default:
			return nil, 0, methodNotAllowed(w, "GET, HEAD, POST")
		}
	}
	relative, ok := strings.CutPrefix(path, "providers/")
	id, resource, _ := strings.Cut(relative, "/")
	if _, err := uuid.Parse(id); !ok || err != nil {
		return nil, 0, errRouteNotFound
	}
	return h.providerResource(w, r, method, id, resource)
}

func (h *handler) providerResource(w http.ResponseWriter, r *http.Request, method, id, resource string) (proto.Message, int, error) {
	ctx := r.Context()
	switch resource {
	case "":
		switch method {
		case http.MethodGet:
			data, err := h.service.providerSettings(ctx, id, "", 0)
			if err != nil {
				return nil, 0, err
			}
			return data.GetItems()[0], http.StatusOK, nil
		case http.MethodPut:
			var request modelsv1.UpdateProviderRequest
			if err := decodeRequest(w, r, &request); err != nil {
				return nil, 0, err
			}
			return nil, http.StatusOK, h.service.updateProvider(ctx, id, &request)
		case http.MethodDelete:
			return nil, http.StatusOK, h.service.deleteProvider(ctx, id)
		default:
			return nil, 0, methodNotAllowed(w, "GET, HEAD, PUT, DELETE")
		}
	case "remote-models":
		if method != http.MethodPost {
			return nil, 0, methodNotAllowed(w, "POST")
		}
		data, failure, err := h.service.listRemoteModels(ctx, id)
		if failure != nil {
			err = errs.New(failure.GetCode(), http.StatusBadGateway, codes.Unavailable, failure.GetMessage())
		}
		return data, http.StatusOK, err
	case "test-connection":
		if method != http.MethodPost {
			return nil, 0, methodNotAllowed(w, "POST")
		}
		data, err := h.service.testConnection(ctx, id)
		return data, http.StatusOK, err
	case "models":
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			return nil, 0, errInvalidModelID
		}
		if modelID, present := query["modelId"]; present {
			if len(modelID) != 1 || !validModelID(modelID[0]) {
				return nil, 0, errInvalidModelID
			}
			return h.modelResource(w, r, method, &commonv1.ModelRef{ProviderId: id, ModelId: modelID[0]})
		}
		if method != http.MethodPost {
			return nil, 0, methodNotAllowed(w, "POST")
		}
		var request modelsv1.CreateModelsRequest
		if err := decodeRequest(w, r, &request); err != nil {
			return nil, 0, err
		}
		data, err := h.service.createModels(ctx, id, &request)
		return data, http.StatusCreated, err
	default:
		return nil, 0, errRouteNotFound
	}
}

func (h *handler) modelResource(w http.ResponseWriter, r *http.Request, method string, ref *commonv1.ModelRef) (proto.Message, int, error) {
	ctx := r.Context()
	switch method {
	case http.MethodGet:
		response, err := h.GetModel(ctx, &modelsv1.GetModelRequest{Ref: ref})
		return response, http.StatusOK, err
	case http.MethodPut:
		var request modelsv1.UpdateModelRequest
		if err := decodeRequest(w, r, &request); err != nil {
			return nil, 0, err
		}
		return nil, http.StatusOK, h.service.updateModel(ctx, ref, &request)
	case http.MethodDelete:
		return nil, http.StatusOK, h.service.deleteModel(ctx, ref)
	default:
		return nil, 0, methodNotAllowed(w, "GET, HEAD, PUT, DELETE")
	}
}

func providerPage(r *http.Request) (string, int, error) {
	query := r.URL.Query()
	cursor, limit := query.Get("cursor"), 20
	if cursor != "" {
		if _, err := uuid.Parse(cursor); err != nil {
			return "", 0, errInvalidPage
		}
	}
	if raw := query.Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 100 {
			return "", 0, errInvalidPage
		}
		limit = value
	}
	return cursor, limit, nil
}

func methodNotAllowed(w http.ResponseWriter, allow string) error {
	w.Header().Set("Allow", allow)
	return errMethodNotAllowed
}

func decodeRequest(w http.ResponseWriter, r *http.Request, request proto.Message) error {
	if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxRequestBytes), request); err != nil {
		return errInvalidJSON
	}
	return nil
}

func serveAsset(w http.ResponseWriter, r *http.Request) error {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return methodNotAllowed(w, "GET, HEAD")
	}
	name := strings.TrimPrefix(r.URL.Path, assetPrefix)
	if !fs.ValidPath(name) || name == "." || strings.Contains(name, "/") {
		return errRouteNotFound
	}
	data, err := site.ReadFile("site/dist/assets/" + name)
	if errors.Is(err, fs.ErrNotExist) {
		return errRouteNotFound
	}
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
	return nil
}
