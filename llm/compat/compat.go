package compat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"

	"github.com/promptrails/langrails"
	"github.com/promptrails/langrails/internal/mediautil"
	"github.com/promptrails/langrails/internal/sse"
)

// Config holds the configuration for an OpenAI-compatible provider.
type Config struct {
	// Name is the provider identifier (e.g., "openai", "deepseek").
	Name string

	// BaseURL is the full URL for the chat completions endpoint.
	BaseURL string

	// APIKey is the authentication key.
	APIKey string

	// ExtraHeaders are additional HTTP headers sent with every request.
	ExtraHeaders map[string]string

	// HTTPClient is an optional custom HTTP client. If nil, a default
	// client with a 5-minute timeout is used.
	HTTPClient *http.Client

	// ReasoningStyle selects how reasoning effort is put on the wire. The
	// "OpenAI-compatible" providers agree on almost everything and not on
	// this, so it cannot be inferred from the endpoint shape. Defaults to
	// ReasoningStyleObject, which is what every provider here used before the
	// field existed.
	ReasoningStyle ReasoningStyle

	// DisableStreamUsage omits OpenAI's stream_options.include_usage request
	// field. It is an escape hatch for older or partial OpenAI-compatible
	// endpoints that reject stream_options. Usage accounting is unavailable for
	// those streams unless the endpoint includes usage without being asked.
	DisableStreamUsage bool
}

// ReasoningStyle is the wire form a provider expects for reasoning effort.
type ReasoningStyle int

const (
	// ReasoningStyleObject sends {"reasoning": {"effort": "..."}}, the
	// OpenRouter form. The zero value, so providers that do not set this keep
	// the behavior they had.
	ReasoningStyleObject ReasoningStyle = iota

	// ReasoningStyleEffortField sends {"reasoning_effort": "..."}, which is
	// what OpenAI's own chat/completions API documents and what its errors
	// name. Providers on this style can also express an explicit "none",
	// which the object form has no way to say.
	ReasoningStyleEffortField
)

// Provider implements langrails.Provider for OpenAI-compatible APIs.
type Provider struct {
	config Config
	client *http.Client
}

// New creates a new OpenAI-compatible provider with the given configuration.
func New(cfg Config) *Provider {
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 5 * 60 * 1e9} // 5 minutes
	}
	return &Provider{config: cfg, client: client}
}

// WithoutStreamUsage disables the stream_options.include_usage request field.
// Pass it to an OpenAI-compatible provider constructor when an older or partial
// endpoint rejects stream_options. The provider will still preserve usage if
// the endpoint includes it without being asked.
func WithoutStreamUsage() func(*Config) {
	return func(cfg *Config) { cfg.DisableStreamUsage = true }
}

// Complete sends a non-streaming completion request.
func (p *Provider) Complete(ctx context.Context, req *langrails.CompletionRequest) (*langrails.CompletionResponse, error) {
	body, err := p.buildRequestBody(req, false)
	if err != nil {
		return nil, err
	}

	respBody, err := p.doRequest(ctx, body)
	if err != nil {
		return nil, err
	}
	defer respBody.Close()

	raw, err := io.ReadAll(respBody)
	if err != nil {
		return nil, fmt.Errorf("%s: failed to read response: %w", p.config.Name, err)
	}

	var oaiResp response
	if err := json.Unmarshal(raw, &oaiResp); err != nil {
		return nil, fmt.Errorf("%s: failed to parse response: %w", p.config.Name, err)
	}

	return p.parseResponse(&oaiResp), nil
}

// BuildRequestBody marshals a completion request to the OpenAI chat-completions
// wire format. It is what the Batch API needs for each request line's body,
// exported so provider packages can reuse the exact request encoding instead of
// reimplementing it. stream should be false for a batch line.
func (p *Provider) BuildRequestBody(req *langrails.CompletionRequest, stream bool) ([]byte, error) {
	return p.buildRequestBody(req, stream)
}

// ParseResponseBody decodes an OpenAI chat-completions response body into a
// completion response, the inverse of [Provider.BuildRequestBody]. It is what
// the Batch API needs to turn each result line's body back into a response.
func (p *Provider) ParseResponseBody(raw []byte) (*langrails.CompletionResponse, error) {
	var oaiResp response
	if err := json.Unmarshal(raw, &oaiResp); err != nil {
		return nil, fmt.Errorf("%s: failed to parse response: %w", p.config.Name, err)
	}
	return p.parseResponse(&oaiResp), nil
}

// Stream sends a streaming completion request and returns a channel of events.
func (p *Provider) Stream(ctx context.Context, req *langrails.CompletionRequest) (<-chan langrails.StreamEvent, error) {
	body, err := p.buildRequestBody(req, true)
	if err != nil {
		return nil, err
	}

	respBody, err := p.doRequest(ctx, body)
	if err != nil {
		return nil, err
	}

	ch := make(chan langrails.StreamEvent, 64)
	go p.readStream(ctx, respBody, ch)
	return ch, nil
}

func (p *Provider) doRequest(ctx context.Context, body []byte) (io.ReadCloser, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.config.BaseURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("%s: failed to create request: %w", p.config.Name, err)
	}

	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+p.config.APIKey)
	for k, v := range p.config.ExtraHeaders {
		httpReq.Header.Set(k, v)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%s: request failed: %w", p.config.Name, err)
	}

	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)

		msg := fmt.Sprintf("status %d", resp.StatusCode)
		var errResp errorResponse
		if json.Unmarshal(raw, &errResp) == nil && errResp.Error.Message != "" {
			msg = errResp.Error.Message
		}

		return nil, &langrails.APIError{
			StatusCode: resp.StatusCode,
			Message:    msg,
			Provider:   p.config.Name,
			RetryAfter: langrails.RetryAfterFromHeader(resp.Header),
		}
	}

	return resp.Body, nil
}

func (p *Provider) readStream(ctx context.Context, body io.ReadCloser, ch chan<- langrails.StreamEvent) {
	defer close(ch)
	defer body.Close()

	reader := sse.NewReader(body)
	var pendingToolCalls []langrails.ToolCall
	var latestUsage *langrails.TokenUsage
	var latestFinish string

	sendDone := func() {
		for i := range pendingToolCalls {
			ch <- langrails.StreamEvent{
				Type:     langrails.EventToolCall,
				ToolCall: &pendingToolCalls[i],
			}
		}
		ch <- langrails.StreamEvent{Type: langrails.EventDone, Usage: latestUsage, FinishReason: latestFinish}
	}

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		event, ok := reader.Next()
		if !ok {
			break
		}

		if event.Data == "[DONE]" {
			sendDone()
			return
		}

		var chunk streamChunk
		if err := json.Unmarshal([]byte(event.Data), &chunk); err != nil {
			ch <- langrails.StreamEvent{
				Type:  langrails.EventError,
				Error: fmt.Errorf("%s: failed to parse stream chunk: %w", p.config.Name, err),
			}
			return
		}

		// Providers may send usage on the finish chunk, in a choices-less
		// terminal chunk, or as running totals. Keep the latest snapshot and
		// publish it exactly once on EventDone so direct channel consumers cannot
		// accidentally double-count multiple cumulative reports.
		if chunk.Usage != nil {
			u := toUsage(*chunk.Usage)
			latestUsage = &u
		}

		if len(chunk.Choices) == 0 {
			continue
		}

		if fr := chunk.Choices[0].FinishReason; fr != "" {
			latestFinish = fr
		}

		delta := chunk.Choices[0].Delta

		// Reasoning (emitted before content, matching provider order)
		if r := firstNonEmpty(delta.ReasoningContent, delta.Reasoning); r != "" {
			ch <- langrails.StreamEvent{
				Type:      langrails.EventReasoning,
				Reasoning: r,
			}
		}

		// Content
		if delta.Content != "" {
			ch <- langrails.StreamEvent{
				Type:    langrails.EventContent,
				Content: delta.Content,
			}
		}

		// Tool calls (accumulate across chunks)
		for _, tc := range delta.ToolCalls {
			for len(pendingToolCalls) <= tc.Index {
				pendingToolCalls = append(pendingToolCalls, langrails.ToolCall{})
			}
			if tc.ID != "" {
				pendingToolCalls[tc.Index].ID = tc.ID
			}
			if tc.Function.Name != "" {
				pendingToolCalls[tc.Index].Name = tc.Function.Name
			}
			if len(tc.Metadata) > 0 {
				pendingToolCalls[tc.Index].Metadata = tc.Metadata
			}
			pendingToolCalls[tc.Index].Arguments += tc.Function.Arguments
			ch <- langrails.StreamEvent{
				Type: langrails.EventToolCallDelta,
				ToolCallDelta: &langrails.ToolCallDelta{
					Index:     tc.Index,
					ID:        tc.ID,
					Name:      tc.Function.Name,
					Arguments: tc.Function.Arguments,
				},
			}
		}
	}

	if err := reader.Err(); err != nil {
		ch <- langrails.StreamEvent{
			Type:  langrails.EventError,
			Error: fmt.Errorf("%s: stream read error: %w", p.config.Name, err),
		}
		return
	}

	// Some compatible endpoints close the connection without a [DONE] marker.
	sendDone()
}

func (p *Provider) buildRequestBody(req *langrails.CompletionRequest, stream bool) ([]byte, error) {
	if err := mediautil.CheckParts(p.config.Name, req, mediaSupport); err != nil {
		return nil, err
	}
	oaiReq := request{
		Model:    req.Model,
		Messages: convertMessages(req),
		Stream:   stream,
	}
	if stream && !p.config.DisableStreamUsage {
		oaiReq.StreamOptions = &streamOptions{IncludeUsage: true}
	}

	if req.Temperature != nil {
		oaiReq.Temperature = req.Temperature
	}
	if req.MaxTokens != nil {
		oaiReq.MaxTokens = req.MaxTokens
	}
	if req.TopP != nil {
		oaiReq.TopP = req.TopP
	}
	if req.FrequencyPenalty != nil {
		oaiReq.FrequencyPenalty = req.FrequencyPenalty
	}
	if req.PresencePenalty != nil {
		oaiReq.PresencePenalty = req.PresencePenalty
	}
	if len(req.Stop) > 0 {
		oaiReq.Stop = req.Stop
	}
	if req.Seed != nil {
		oaiReq.Seed = req.Seed
	}

	// Reasoning effort. An explicit ReasoningEffort wins; otherwise a
	// ReasoningBudget is mapped to the nearest effort level.
	//
	// ReasoningNone is deliberately carried through rather than dropped: on the
	// effort-field style it is the whole point, since a model that reasons by
	// default has to be told not to. On the object style it is unrepresentable,
	// so it falls through to "say nothing", which is the closest that form gets.
	effort := ""
	switch {
	case req.ReasoningEffort != "":
		effort = string(req.ReasoningEffort)
	case req.ReasoningBudget != nil:
		effort = "medium"
		if *req.ReasoningBudget <= 1024 {
			effort = "low"
		} else if *req.ReasoningBudget >= 16384 {
			effort = "high"
		}
	}
	if effort != "" {
		if p.config.ReasoningStyle == ReasoningStyleEffortField {
			oaiReq.ReasoningEffort = effort
		} else if req.ReasoningEffort.Requested() || req.ReasoningBudget != nil {
			oaiReq.Reasoning = &reasoningParam{Effort: effort}
		}
	}

	if len(req.Tools) > 0 {
		oaiReq.Tools = convertTools(req.Tools)
	}
	if tc := convertToolChoice(req.ToolChoice); tc != nil {
		oaiReq.ToolChoice = tc
	}

	// Built-in web search (OpenAI web_search_options). Other compat providers
	// (e.g. Perplexity sonar) search implicitly by model and ignore this field
	// but still return citations, which are parsed in parseResponse.
	//
	// Note: The unified WebSearchOptions fields (MaxUses, AllowedDomains,
	// BlockedDomains, UserLocation) are Anthropic/Gemini-specific and have no
	// equivalent in the OpenAI-compatible web_search_options endpoint. They
	// are silently ignored here; only the presence of a web search server tool
	// is honoured (enabling the provider's built-in search).
	if hasWebSearch(req.ServerTools) {
		oaiReq.WebSearchOptions = &webSearchOptions{}
	}

	switch {
	case len(req.OutputSchema) > 0:
		schema := enforceStrictSchema(req.OutputSchema)
		oaiReq.ResponseFormat = &responseFormat{
			Type: "json_schema",
			JSONSchema: &jsonSchemaParam{
				Name:   "response",
				Schema: schema,
				Strict: true,
			},
		}
	case req.ResponseFormat == langrails.ResponseFormatJSONObject:
		oaiReq.ResponseFormat = &responseFormat{Type: "json_object"}
	}

	return json.Marshal(oaiReq)
}

// convertToolChoice maps the unified ToolChoice to the OpenAI tool_choice value
// (a string for auto/none/required, or an object for a specific tool). Returns
// nil when no tool choice is set.
func convertToolChoice(tc *langrails.ToolChoice) interface{} {
	if tc == nil {
		return nil
	}
	switch tc.Mode {
	case langrails.ToolChoiceAuto:
		return "auto"
	case langrails.ToolChoiceNone:
		return "none"
	case langrails.ToolChoiceRequired:
		return "required"
	case langrails.ToolChoiceTool:
		var fn toolChoiceFunction
		fn.Type = "function"
		fn.Function.Name = tc.Name
		return fn
	default:
		return nil
	}
}

// firstNonEmpty returns the first non-empty string from values.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// toUsage maps the OpenAI usage object (including the optional cached/reasoning
// token details) to the unified TokenUsage.
func toUsage(u usage) langrails.TokenUsage {
	tu := langrails.TokenUsage{
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
		TotalTokens:      u.TotalTokens,
	}
	if u.PromptTokensDetails != nil {
		tu.CachedTokens = u.PromptTokensDetails.CachedTokens
	}
	if u.CompletionTokensDetails != nil {
		tu.ReasoningTokens = u.CompletionTokensDetails.ReasoningTokens
	}
	return tu
}

func (p *Provider) parseResponse(resp *response) *langrails.CompletionResponse {
	result := &langrails.CompletionResponse{
		Model: resp.Model,
		Usage: toUsage(resp.Usage),
	}

	if len(resp.Choices) > 0 {
		choice := resp.Choices[0]
		result.Content = choice.Message.Content
		result.Thinking = firstNonEmpty(choice.Message.ReasoningContent, choice.Message.Reasoning)
		result.FinishReason = choice.FinishReason

		for _, tc := range choice.Message.ToolCalls {
			result.ToolCalls = append(result.ToolCalls, langrails.ToolCall{
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments,
				Metadata:  tc.Metadata,
			})
		}

		// OpenAI-style inline url_citation annotations.
		for _, a := range choice.Message.Annotations {
			if a.Type == "url_citation" && a.URLCitation != nil {
				result.Citations = append(result.Citations, langrails.Citation{
					URL:        a.URLCitation.URL,
					Title:      a.URLCitation.Title,
					StartIndex: a.URLCitation.StartIndex,
					EndIndex:   a.URLCitation.EndIndex,
				})
			}
		}
	}

	// Perplexity-style top-level citation URLs.
	for _, u := range resp.Citations {
		result.Citations = append(result.Citations, langrails.Citation{URL: u})
	}

	return result
}

// hasWebSearch reports whether the server tools include web search.
func hasWebSearch(tools []langrails.ServerTool) bool {
	for _, st := range tools {
		if st.Type == langrails.ServerToolWebSearch {
			return true
		}
	}
	return false
}

// audioFormats maps accepted audio media types to the input_audio format.
var audioFormats = map[string]string{
	"audio/wav":   "wav",
	"audio/x-wav": "wav",
	"audio/wave":  "wav",
	"audio/mpeg":  "mp3",
	"audio/mp3":   "mp3",
}

// mediaSupport is what the OpenAI chat-completions format can carry: audio
// as input_audio (wav/mp3), documents as inline file data. Whether a given
// compat provider's models accept them is up to that provider.
var mediaSupport = mediautil.Support{
	Audio:        true,
	AudioFormats: []string{"audio/wav", "audio/x-wav", "audio/wave", "audio/mpeg", "audio/mp3"},
	DocumentData: true,
}

func convertMessages(req *langrails.CompletionRequest) []message {
	var msgs []message

	if req.SystemPrompt != "" {
		msgs = append(msgs, message{
			Role:    "system",
			Content: req.SystemPrompt,
		})
	}

	for _, m := range req.Messages {
		msg := message{
			Role: string(m.Role),
		}

		// Multimodal content parts
		if len(m.ContentParts) > 0 {
			parts := make([]contentPart, 0, len(m.ContentParts))
			for _, p := range m.ContentParts {
				switch p.Type {
				case "text":
					parts = append(parts, contentPart{Type: "text", Text: p.Text})
				case "image":
					parts = append(parts, contentPart{
						Type:     "image_url",
						ImageURL: &imageURL{URL: p.ImageURL},
					})
				case langrails.ContentAudio:
					parts = append(parts, contentPart{
						Type:       "input_audio",
						InputAudio: &inputAudio{Data: p.Data, Format: audioFormats[p.MediaType]},
					})
				case langrails.ContentDocument:
					parts = append(parts, contentPart{
						Type: "file",
						File: &fileInput{
							Filename: mediautil.Filename(p.Filename, len(parts)+1),
							FileData: mediautil.DataURI(p.MediaType, p.Data),
						},
					})
				}
			}
			msg.Content = parts
		} else {
			msg.Content = m.Content
		}

		if m.ToolCallID != "" {
			msg.ToolCallID = m.ToolCallID
		}

		if len(m.ToolCalls) > 0 {
			for _, tc := range m.ToolCalls {
				msg.ToolCalls = append(msg.ToolCalls, toolCall{
					ID:   tc.ID,
					Type: "function",
					Function: functionCall{
						Name:      tc.Name,
						Arguments: tc.Arguments,
					},
					Metadata: tc.Metadata,
				})
			}
		}

		msgs = append(msgs, msg)
	}

	return msgs
}

func convertTools(tools []langrails.ToolDefinition) []tool {
	result := make([]tool, len(tools))
	for i, t := range tools {
		result[i] = tool{
			Type: "function",
			Function: functionDef{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.Parameters,
			},
		}
	}
	return result
}

// StrictSchema rewrites a JSON schema for OpenAI's strict structured-output
// mode, as the chat-completions request does (see enforceStrictSchema), for
// other OpenAI request formats that need the same.
func StrictSchema(schema []byte) json.RawMessage {
	return enforceStrictSchema(schema)
}

// enforceStrictSchema rewrites a JSON schema to satisfy OpenAI's strict
// mode, which applies to every object in the schema, not only the root:
// each object gets additionalProperties: false and must list all of its
// properties as required. A property that was optional is kept optional by
// making it nullable instead, which is how strict mode expresses "may be
// absent". Schemas that do not parse are returned unchanged.
func enforceStrictSchema(schema []byte) json.RawMessage {
	var s map[string]interface{}
	if err := json.Unmarshal(schema, &s); err != nil {
		return schema
	}
	strictify(s)
	out, err := json.Marshal(s)
	if err != nil {
		return schema
	}
	return out
}

func strictify(s map[string]interface{}) {
	if items, ok := s["items"].(map[string]interface{}); ok {
		strictify(items)
	}
	if ap, ok := s["additionalProperties"].(map[string]interface{}); ok {
		// A map-shaped object (free-form keys) cannot be strict; leave it.
		strictify(ap)
		return
	}
	props, ok := s["properties"].(map[string]interface{})
	if !ok && s["type"] != "object" {
		return
	}
	s["additionalProperties"] = false

	required := map[string]bool{}
	if req, ok := s["required"].([]interface{}); ok {
		for _, r := range req {
			if name, ok := r.(string); ok {
				required[name] = true
			}
		}
	}
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)

	all := make([]interface{}, 0, len(props))
	for _, name := range names {
		p, ok := props[name].(map[string]interface{})
		if ok {
			strictify(p)
			if !required[name] {
				makeNullable(p)
			}
		}
		all = append(all, name)
	}
	s["required"] = all
}

// makeNullable lets a property accept null in addition to its own type.
func makeNullable(p map[string]interface{}) {
	switch t := p["type"].(type) {
	case string:
		if t != "null" {
			p["type"] = []interface{}{t, "null"}
		}
	case []interface{}:
		for _, v := range t {
			if v == "null" {
				return
			}
		}
		p["type"] = append(t, "null")
	default:
		return
	}
	if enum, ok := p["enum"].([]interface{}); ok {
		p["enum"] = append(enum, nil)
	}
}
