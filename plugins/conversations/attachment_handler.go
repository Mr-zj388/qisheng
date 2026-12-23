package conversations

import (
	"errors"
	"io"
	"net/http"

	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	"github.com/google/uuid"
)

const maxAttachmentMultipartOverhead = 64 << 10

func (h *handler) serveAttachments(w http.ResponseWriter, r *http.Request, current *session, id, attachmentID string) error {
	if attachmentID == "" {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			return errMethodNotAllowed
		}
		return h.serveUploadAttachment(w, r, current, id)
	}
	if _, err := uuid.Parse(attachmentID); err != nil {
		return errAttachmentNotFound
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		return h.serveReadAttachment(w, r, current, attachmentID)
	case http.MethodDelete:
		return writeData(w, http.StatusOK, nil, h.service.deleteDraftAttachment(r.Context(), current, attachmentID))
	default:
		w.Header().Set("Allow", "GET, HEAD, DELETE")
		return errMethodNotAllowed
	}
}

func (h *handler) serveUploadAttachment(w http.ResponseWriter, r *http.Request, current *session, id string) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxAttachmentBytes+maxAttachmentMultipartOverhead)
	reader, err := r.MultipartReader()
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return errAttachmentTooLarge
		}
		return errInvalidAttachment
	}
	var raw []byte
	var found bool
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				return errAttachmentTooLarge
			}
			return errInvalidAttachment
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(part, maxAttachmentBytes+1))
		_ = part.Close()
		if readErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(readErr, &maxErr) {
				return errAttachmentTooLarge
			}
			return errInvalidAttachment
		}
		if len(data) > maxAttachmentBytes {
			return errAttachmentTooLarge
		}
		raw = data
		found = true
		break
	}
	if !found || len(raw) == 0 {
		return errInvalidAttachment
	}
	att, err := h.service.uploadAttachment(r.Context(), current, raw)
	if err != nil {
		return err
	}
	w.Header().Set("Location", attachmentURL(id, att.GetId()))
	return writeData(w, http.StatusCreated, &conversationsv1.UploadAttachmentResponse{Attachment: att}, nil)
}

func (h *handler) serveReadAttachment(w http.ResponseWriter, r *http.Request, current *session, attachmentID string) error {
	opened, err := h.service.openAttachment(r.Context(), current, attachmentID, r.URL.Query().Get("variant"))
	if err != nil {
		return err
	}
	defer func() { _ = opened.file.Close() }()
	w.Header().Set("Content-Type", opened.mimeType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Header().Set("ETag", `"`+opened.hash+`"`)
	http.ServeContent(w, r, attachmentID, opened.modTime, opened.file)
	return nil
}
