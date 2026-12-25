package conversations

import (
	"context"
	"io"
	"net/http"
	"strings"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	cv "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/protobuf/proto"
)

const controlPrefix = "/api/conversations/control/"

func (h *handler) controlHTTP(w http.ResponseWriter, r *http.Request, path string) error {
	id, path, _ := strings.Cut(path, "/")
	c, err := h.service.findSession(id)
	if err != nil {
		return err
	}
	body := http.MaxBytesReader(w, r.Body, maxQuestionRequestBytes)
	if path == "approval-mode" {
		if r.Method != http.MethodPut {
			return errMethodNotAllowed
		}
		var req cv.SetApprovalModeRequest
		if err := httpx.DecodeJSON(body, &req); err != nil {
			return errInvalidJSON
		}
		if req.Mode == nil || req.GetMode() < 0 || req.GetMode() > commonv1.ApprovalMode_APPROVAL_MODE_FULL_ACCESS {
			return errControlInvalid
		}
		return writeData(w, http.StatusOK, nil, h.service.setApprovalMode(c, &req))
	}
	path, ok := strings.CutPrefix(path, "runs/")
	if !ok {
		return errNotFound
	}
	runID, action, _ := strings.Cut(path, "/")
	if r.Method != http.MethodPost {
		return errMethodNotAllowed
	}
	var req interface {
		proto.Message
		GetViewRevision() string
	}
	switch action {
	case "approvals":
		req = &cv.DecideApprovalsRequest{}
	case "resume":
		req = &cv.ResumeRunRequest{}
	case "extend":
		req = &cv.ExtendRunRequest{}
	default:
		return errNotFound
	}
	if err := httpx.DecodeJSON(body, req); err != nil {
		return errInvalidJSON
	}
	err = h.service.controlRun(r.Context(), c, runID, req)
	return writeData(w, http.StatusAccepted, &cv.RunControlResponse{RunId: runID, EventsUrl: conversationsPath + "/" + id + "/events"}, err)
}

func (h *handler) readSpill(ctx context.Context, c *session, runID, callID string, send func([]byte) error) error {
	c.mu.Lock()
	if c.state.DeletedAt != "" {
		c.mu.Unlock()
		return errNotFound
	}
	var hash string
	err := h.service.readBranch(ctx, c, func(record *cv.ConversationEvent) {
		if record.RunId == runID && record.GetRun().GetItemCompleted().GetToolResult().GetCallId() == callID && record.Spill != nil {
			hash = record.Spill.Hash
		}
	})
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if hash == "" {
		return errNotFound
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := h.service.tools.ReadSpill(ctx, &toolsv1.ReadSpillRequest{Hash: hash})
	if err != nil {
		return err
	}
	for {
		chunk, err := stream.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := send(chunk.Data); err != nil {
			return err
		}
	}
}
