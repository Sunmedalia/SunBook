package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"sunbook/internal/config"
)

const maxModelsResponseBytes = 4 * 1024 * 1024

// RemoteModel describes one model entry discovered dynamically from a provider's
// /models endpoint, including optional context limits when reported by the API.
type RemoteModel struct {
	ID              string
	DisplayName     string
	ContextWindow   int
	MaxOutputTokens int
}

// FetchModels queries the configured LLM provider's models listing API using the
// exact same TLS, custom header, SSH-network proxy, and secret-redaction settings
// as streaming inference.
func FetchModels(ctx context.Context, providerID string, cfg config.LLMProviderConfig, apiKey, proxyURL string) ([]RemoteModel, error) {
	kind := strings.ToLower(strings.TrimSpace(cfg.Kind))
	var defaultBase string
	switch kind {
	case "anthropic":
		defaultBase = defaultAnthropicBaseURL
	case "openai-chat", "openai-responses":
		defaultBase = defaultOpenAIBaseURL
	case "gemini":
		defaultBase = defaultGeminiBaseURL
	default:
		return nil, fmt.Errorf("unsupported provider kind %q", cfg.Kind)
	}

	base, err := newBaseHTTPClient(providerID, cfg, apiKey, proxyURL, defaultBase)
	if err != nil {
		return nil, err
	}
	return base.fetchModels(ctx)
}

func (b *baseHTTPClient) fetchModels(ctx context.Context) ([]RemoteModel, error) {
	switch b.kind {
	case "anthropic":
		if b.apiKey == "" {
			return nil, &APIError{Provider: b.id, StatusCode: 401, Message: "missing Anthropic API key", Kind: ErrAuth}
		}
		endpoint := b.baseURL + "/v1/models?limit=200"
		if strings.HasSuffix(b.baseURL, "/v1") {
			endpoint = b.baseURL + "/models?limit=200"
		}
		raw, err := b.getJSON(ctx, endpoint, func(r *http.Request) {
			r.Header.Set("x-api-key", b.apiKey)
			r.Header.Set("anthropic-version", anthropicAPIVersion)
		}, func(status int, raw []byte, hdr http.Header) *APIError {
			var env struct {
				Error struct {
					Type    string `json:"type"`
					Message string `json:"message"`
				} `json:"error"`
			}
			msg, code := string(raw), ""
			if json.Unmarshal(raw, &env) == nil && env.Error.Message != "" {
				code, msg = env.Error.Type, env.Error.Message
			}
			return classifyProviderError(b.id, status, code, msg, parseRetryAfter(hdr), b.secrets()...)
		})
		if err != nil {
			return nil, err
		}
		var body struct {
			Data []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, fmt.Errorf("%s models response decode failed: %w", b.id, err)
		}
		out := make([]RemoteModel, 0, len(body.Data))
		for _, item := range body.Data {
			if id := strings.TrimSpace(item.ID); id != "" {
				out = append(out, RemoteModel{ID: id, DisplayName: strings.TrimSpace(item.DisplayName)})
			}
		}
		return finalizeRemoteModels(out), nil

	case "gemini":
		if b.apiKey == "" {
			return nil, &APIError{Provider: b.id, StatusCode: 401, Message: "missing Gemini API key", Kind: ErrAuth}
		}
		endpoint := b.baseURL + "/models?pageSize=200"
		raw, err := b.getJSON(ctx, endpoint, func(r *http.Request) {
			r.Header.Set("x-goog-api-key", b.apiKey)
		}, func(status int, raw []byte, hdr http.Header) *APIError {
			var env struct {
				Error struct {
					Status  string `json:"status"`
					Message string `json:"message"`
				} `json:"error"`
			}
			msg, code := string(raw), ""
			if json.Unmarshal(raw, &env) == nil && env.Error.Message != "" {
				code, msg = env.Error.Status, env.Error.Message
			}
			return classifyProviderError(b.id, status, code, msg, parseRetryAfter(hdr), b.secrets()...)
		})
		if err != nil {
			return nil, err
		}
		var body struct {
			Models []struct {
				Name                       string   `json:"name"`
				DisplayName                string   `json:"displayName"`
				InputTokenLimit            int      `json:"inputTokenLimit"`
				OutputTokenLimit           int      `json:"outputTokenLimit"`
				SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
			} `json:"models"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, fmt.Errorf("%s models response decode failed: %w", b.id, err)
		}
		out := make([]RemoteModel, 0, len(body.Models))
		for _, m := range body.Models {
			if len(m.SupportedGenerationMethods) > 0 {
				okGen := false
				for _, meth := range m.SupportedGenerationMethods {
					if meth == "generateContent" || meth == "streamGenerateContent" {
						okGen = true
						break
					}
				}
				if !okGen {
					continue
				}
			}
			id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(m.Name), "models/"))
			if id == "" {
				continue
			}
			out = append(out, RemoteModel{
				ID:              id,
				DisplayName:     strings.TrimSpace(m.DisplayName),
				ContextWindow:   clampReasonableContext(m.InputTokenLimit),
				MaxOutputTokens: clampReasonableMaxOut(m.OutputTokenLimit),
			})
		}
		return finalizeRemoteModels(out), nil

	default: // "openai-chat", "openai-responses"
		root := b.baseURL
		root = strings.TrimSuffix(root, "/chat/completions")
		root = strings.TrimSuffix(root, "/responses")
		root = strings.TrimRight(root, "/")
		endpoint := root + "/models"
		raw, err := b.getJSON(ctx, endpoint, func(r *http.Request) {
			if b.apiKey != "" {
				r.Header.Set("Authorization", "Bearer "+b.apiKey)
			}
		}, func(status int, raw []byte, hdr http.Header) *APIError {
			return parseOpenAIError(b.id, status, raw, hdr, b.secrets()...)
		})
		if err != nil {
			return nil, err
		}
		return parseOpenAIModelsResponse(b.id, raw)
	}
}

func (b *baseHTTPClient) getJSON(ctx context.Context, endpoint string, setHeaders func(*http.Request), parseErr func(status int, body []byte, hdr http.Header) *APIError) ([]byte, error) {
	resp, err := b.doWithRetry(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		if setHeaders != nil {
			setHeaders(req)
		}
		return req, nil
	}, parseErr)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxModelsResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("%s read models body: %s", b.id, redactSecrets(err.Error(), b.secrets()...))
	}
	return data, nil
}

func parseOpenAIModelsResponse(providerID string, raw []byte) ([]RemoteModel, error) {
	type oaModel struct {
		ID                  string `json:"id"`
		Name                string `json:"name"`
		DisplayName         string `json:"display_name"`
		ContextLength       int    `json:"context_length"`
		ContextWindow       int    `json:"context_window"`
		MaxContextLength    int    `json:"max_context_length"`
		MaxModelLen         int    `json:"max_model_len"`
		MaxCompletionTokens int    `json:"max_completion_tokens"`
		MaxOutputTokens     int    `json:"max_output_tokens"`
		TopProvider         *struct {
			ContextLength       int `json:"context_length"`
			MaxCompletionTokens int `json:"max_completion_tokens"`
		} `json:"top_provider"`
	}
	var env struct {
		Data   []oaModel `json:"data"`
		Models []oaModel `json:"models"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		// Some OpenAI-compatible gateways return a bare JSON array of models.
		var arr []oaModel
		if err2 := json.Unmarshal(raw, &arr); err2 != nil {
			return nil, fmt.Errorf("%s models response decode failed: %w", providerID, err)
		}
		env.Data = arr
	}
	list := env.Data
	if len(list) == 0 {
		list = env.Models
	}
	out := make([]RemoteModel, 0, len(list))
	for _, m := range list {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			id = strings.TrimSpace(m.Name)
		}
		if id == "" {
			continue
		}
		name := strings.TrimSpace(m.DisplayName)
		if name == "" && strings.TrimSpace(m.Name) != "" && !strings.EqualFold(strings.TrimSpace(m.Name), id) {
			name = strings.TrimSpace(m.Name)
		}
		ctxWin := firstPositive(m.ContextWindow, m.ContextLength, m.MaxContextLength, m.MaxModelLen)
		maxOut := firstPositive(m.MaxOutputTokens, m.MaxCompletionTokens)
		if m.TopProvider != nil {
			if ctxWin == 0 {
				ctxWin = m.TopProvider.ContextLength
			}
			if maxOut == 0 {
				maxOut = m.TopProvider.MaxCompletionTokens
			}
		}
		out = append(out, RemoteModel{
			ID:              id,
			DisplayName:     name,
			ContextWindow:   clampReasonableContext(ctxWin),
			MaxOutputTokens: clampReasonableMaxOut(maxOut),
		})
	}
	return finalizeRemoteModels(out), nil
}

func firstPositive(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func clampReasonableContext(v int) int {
	if v < 8192 {
		return 0
	}
	if v > 2000000 {
		return 2000000
	}
	return v
}

func clampReasonableMaxOut(v int) int {
	if v < 256 {
		return 0
	}
	if v > 200000 {
		return 200000
	}
	return v
}

func isNonChatUtilityModel(id string) bool {
	low := strings.ToLower(strings.TrimSpace(id))
	for _, needle := range []string{
		"text-embedding", "embedding-", "embed-", "-embedding",
		"whisper", "tts-", "dall-e", "gpt-image", "chatgpt-image",
		"moderation", "omni-moderation", "babbage-", "davinci-",
		"realtime-preview", "audio-preview", "transcribe",
		"imagen-", "veo-", "lyria-", "aqa",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func finalizeRemoteModels(in []RemoteModel) []RemoteModel {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]int, len(in))
	dedup := make([]RemoteModel, 0, len(in))
	for _, m := range in {
		key := strings.ToLower(strings.TrimSpace(m.ID))
		if key == "" {
			continue
		}
		if idx, exists := seen[key]; exists {
			if dedup[idx].ContextWindow == 0 && m.ContextWindow > 0 {
				dedup[idx].ContextWindow = m.ContextWindow
			}
			if dedup[idx].MaxOutputTokens == 0 && m.MaxOutputTokens > 0 {
				dedup[idx].MaxOutputTokens = m.MaxOutputTokens
			}
			if dedup[idx].DisplayName == "" && m.DisplayName != "" {
				dedup[idx].DisplayName = m.DisplayName
			}
			continue
		}
		seen[key] = len(dedup)
		dedup = append(dedup, m)
	}
	filtered := make([]RemoteModel, 0, len(dedup))
	for _, m := range dedup {
		if !isNonChatUtilityModel(m.ID) {
			filtered = append(filtered, m)
		}
	}
	if len(filtered) > 0 {
		dedup = filtered
	}
	sort.Slice(dedup, func(i, j int) bool {
		return strings.ToLower(dedup[i].ID) < strings.ToLower(dedup[j].ID)
	})
	return dedup
}
