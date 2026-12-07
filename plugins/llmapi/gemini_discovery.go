package llmapi

import (
	"context"
	"encoding/json"
	"io"
	"net/url"
	"slices"
	"strings"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
)

type geminiModelPage struct {
	Models []struct {
		Name        string   `json:"name"`
		DisplayName string   `json:"displayName"`
		Methods     []string `json:"supportedGenerationMethods"`
	} `json:"models"`
	NextPageToken string `json:"nextPageToken"`
}

func (h *handler) listGeminiModels(ctx context.Context, provider *modelsv1.ProviderCredentials) (*modelsv1.ListRemoteModelsResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	result := &modelsv1.ListRemoteModelsResponse{}
	seenIDs := make(map[string]bool)
	seenTokens := make(map[string]bool)
	for token := ""; ; {
		page, failure, err := h.geminiModelsPage(ctx, provider, token)
		if failure != nil || err != nil {
			return &modelsv1.ListRemoteModelsResponse{Error: failure}, err
		}
		for _, entry := range page.Models {
			id, ok := strings.CutPrefix(entry.Name, "models/")
			if !ok || !geminiModelID.MatchString(id) || seenIDs[id] || !slices.Contains(entry.Methods, "generateContent") {
				continue
			}
			seenIDs[id] = true
			name := strings.TrimSpace(entry.DisplayName)
			if name == "" {
				name = id
			}
			result.Models = append(result.Models, &modelsv1.Model{
				Ref: &commonv1.ModelRef{ProviderId: provider.GetConfig().GetId(), ModelId: id}, Name: name,
			})
		}
		token = page.NextPageToken
		if token == "" {
			return result, nil
		}
		if seenTokens[token] {
			return &modelsv1.ListRemoteModelsResponse{Error: invalidDiscoveryAddress()}, nil
		}
		seenTokens[token] = true
	}
}

func (h *handler) geminiModelsPage(ctx context.Context, provider *modelsv1.ProviderCredentials, token string) (geminiModelPage, *commonv1.RunError, error) {
	endpoint := provider.GetConfig().GetBaseUrl() + "/models"
	if token != "" {
		endpoint += "?pageToken=" + url.QueryEscape(token)
	}
	var page geminiModelPage
	response, failure, err := h.discoveryRequest(ctx, provider, endpoint)
	if failure != nil || err != nil {
		return page, failure, err
	}
	defer func() { _ = response.Body.Close() }()
	body := &io.LimitedReader{R: response.Body, N: maxModelListBytes + 1}
	decoder := json.NewDecoder(body)
	if err := decoder.Decode(&page); err != nil {
		if ctx.Err() != nil {
			return page, transportFailure(ctx, err, false).GetError(), nil
		}
		return page, invalidDiscoveryAddress(), nil
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF || body.N <= 0 || page.Models == nil {
		return page, invalidDiscoveryAddress(), nil
	}
	return page, nil, nil
}
