package conversations

import (
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/grpc/codes"
)

const maxTitleRequestBytes = 4 << 10

func (h *handler) serveRename(w http.ResponseWriter, r *http.Request, current *session) error {
	var request conversationsv1.RenameConversationRequest
	if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxTitleRequestBytes), &request); err != nil {
		return errs.New("INVALID_JSON", http.StatusBadRequest, codes.InvalidArgument, "请求须包含有效的会话标题 JSON")
	}
	title := strings.TrimSpace(request.GetTitle())
	if title == "" || strings.ContainsAny(title, "\r\n") || utf8.RuneCountInString(title) > maxTitleLength {
		return errInvalidTitle
	}
	return writeData(w, http.StatusOK, nil, h.service.renameConversation(r.Context(), current, title))
}

func serveExport(w http.ResponseWriter, r *http.Request, current *session, id string) error {
	file, content, err := current.openExport()
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	name := id + ".jsonl"
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", "attachment; filename="+name)
	http.ServeContent(w, r, name, time.Time{}, content)
	return nil
}
