package llmapi

import (
	"context"
	"encoding/json"
	"io"
	"net/url"
	"strings"
	"unicode"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
)

type anthropicModelPage struct {
	Data []struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
	} `json:"data"`
	HasMore bool   `json:"has_more"`
	LastID  string `json:"last_id"`
}

func (h *handler) listAnthropicModels(ctx context.Context, provider *modelsv1.ProviderCredentials, probe bool) (*modelsv1.ListRemoteModelsResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	const path = "/v1/models"
	target := path
	result := &modelsv1.ListRemoteModelsResponse{}
	seenModels := make(map[string]bool)
	seenCursors := make(map[string]bool)
	for {
		response, failure, err := h.discoveryRequest(ctx, provider, target)
		if failure != nil || err != nil {
			return &modelsv1.ListRemoteModelsResponse{Error: failure}, err
		}
		var page anthropicModelPage
		body := &io.LimitedReader{R: response.Body, N: maxModelListBytes + 1}
		decoder := json.NewDecoder(body)
		decodeErr := decoder.Decode(&page)
		valid := decodeErr == nil && decoder.Decode(new(json.RawMessage)) == io.EOF && body.N > 0 && page.Data != nil
		_ = response.Body.Close()
		if !valid {
			failure := invalidDiscoveryAddress()
			if ctx.Err() != nil {
				failure = transportFailure(ctx, decodeErr, false).GetError()
			}
			return &modelsv1.ListRemoteModelsResponse{Error: failure}, nil
		}
		if probe {
			return result, nil
		}
		for _, entry := range page.Data {
			if !isAnthropicModelID(entry.ID) || seenModels[entry.ID] {
				continue
			}
			seenModels[entry.ID] = true
			name := strings.TrimSpace(entry.DisplayName)
			if name == "" {
				name = entry.ID
			}
			result.Models = append(result.Models, &modelsv1.Model{
				Ref:  &commonv1.ModelRef{ProviderId: provider.GetConfig().GetId(), ModelId: entry.ID},
				Name: name,
			})
		}
		if !page.HasMore {
			return result, nil
		}
		if !isAnthropicModelID(page.LastID) || seenCursors[page.LastID] {
			return &modelsv1.ListRemoteModelsResponse{Error: invalidDiscoveryAddress()}, nil
		}
		seenCursors[page.LastID] = true
		target = path + "?" + url.Values{"after_id": {page.LastID}}.Encode()
	}
}

func isAnthropicModelID(id string) bool {
	return id != "" && len(id) <= 256 && !strings.ContainsFunc(id, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	})
}
