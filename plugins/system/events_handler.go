package system

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"

	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	systemv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/system/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
)

const pluginStateChanged = "plugin_state_changed"

func (h handler) watchPluginStates(w http.ResponseWriter, r *http.Request) error {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return invalidEventCursor
	}
	cursor := httpx.LastEventID(r)
	if cursor == "" {
		cursor = query.Get("after")
	}
	var after uint64
	if cursor != "" {
		after, err = strconv.ParseUint(cursor, 10, 64)
		if err != nil {
			return invalidEventCursor
		}
	}
	if after != 0 {
		// 在刷新响应头之前拒绝超出本次内核运行记录的游标。
		snapshot, err := h.plugins.ListPlugins(r.Context(), &kernelv1.ListPluginsRequest{})
		if err != nil {
			return err
		}
		if after > snapshot.GetLastSequence() {
			return invalidEventCursor
		}
	}
	stream, err := httpx.NewSSEWriter(w, r)
	if errors.Is(err, httpx.ErrSSEHead) {
		return nil
	}
	if err != nil {
		return err
	}
	defer stream.Close()

	changes, err := h.plugins.WatchPluginStates(stream.Context(), &kernelv1.WatchPluginStatesRequest{AfterSequence: after})
	if err != nil {
		return err
	}
	for {
		update, err := changes.Recv()
		if r.Context().Err() != nil || errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if cause := context.Cause(stream.Context()); cause != nil {
				return cause
			}
			return err
		}
		change := update.GetChange()
		if err := stream.WriteEvent(strconv.FormatUint(change.GetSequence(), 10), pluginStateChanged,
			&systemv1.WatchPluginStatesResponse{Change: change}); err != nil {
			return err
		}
	}
}
