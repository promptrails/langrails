package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/promptrails/langrails"
	"github.com/promptrails/langrails/internal/httpjson"
	"github.com/promptrails/langrails/internal/mediautil"
	"github.com/promptrails/langrails/internal/sse"
)

const (
	defaultBaseURL   = "https://api.anthropic.com/v1/messages"
	defaultMaxTokens = 4096
	apiVersion       = "2023-06-01"
)

// Provider implements langrails.Provider for Anthropic's Messages API. It also
// implements [langrails.FileStore] (Files API) and [langrails.BatchProcessor]
// (Message Batches API).
type Provider struct {
	apiKey  string
	baseURL string
	client  *http.Client

	// apiRoot is the /v1 root derived from the configured base URL, the
	// parent of /files and /messages/batches.
	apiRoot string
	rest    *httpjson.Client
}

// Option configures the Anthropic provider.
type Option func(*Provider)

// WithBaseURL sets a custom base URL.
func WithBaseURL(url string) Option {
	return func(p *Provider) {
		p.baseURL = url
	}
}

// WithHTTPClient sets a custom HTTP client.
func WithHTTPClient(client *http.Client) Option {
	return func(p *Provider) {
		p.client = client
	}
}

// New creates a new Anthropic provider with the given API key and options.
func New(apiKey string, opts ...Option) *Provider {
	p := &Provider{
		apiKey:  apiKey,
		baseURL: defaultBaseURL,
		client:  &http.Client{Timeout: 5 * 60 * 1e9},
	}
	for _, opt := range opts {
		opt(p)
	}
	p.apiRoot = anthropicAPIRoot(p.baseURL)
	p.rest = &httpjson.Client{
		Provider:     "anthropic",
		HTTP:         p.client,
		Headers:      map[string]string{"x-api-key": p.apiKey, "anthropic-version": apiVersion},
		ErrorMessage: httpjson.OpenAIError,
	}
	return p
}

// anthropicAPIRoot derives the /v1 root (the parent of /files and
// /messages/batches) from the configured messages base URL. A URL that does
// not end in /messages — a test server, say — is used unchanged.
func anthropicAPIRoot(base string) string {
	if root, ok := strings.CutSuffix(base, "/messages"); ok {
		return root
	}
	return strings.TrimRight(base, "/")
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
		return nil, fmt.Errorf("anthropic: failed to read response: %w", err)
	}

	var resp response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("anthropic: failed to parse response: %w", err)
	}

	return p.parseResponse(&resp), nil
}

// BuildRequestBody marshals a completion request to Anthropic's Messages wire
// format. It is what the Message Batches API needs for each request's params,
// exported so the batch code can reuse the exact request encoding. stream
// should be false for a batch request.
func (p *Provider) BuildRequestBody(req *langrails.CompletionRequest, stream bool) ([]byte, error) {
	return p.buildRequestBody(req, stream)
}

// ParseResponseBody decodes an Anthropic Messages response body into a
// completion response, the inverse of [Provider.BuildRequestBody]. It is what
// the Batch API needs to turn each succeeded result's message back into a
// response.
func (p *Provider) ParseResponseBody(raw []byte) (*langrails.CompletionResponse, error) {
	var resp response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("anthropic: failed to parse response: %w", err)
	}
	return p.parseResponse(&resp), nil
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
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("anthropic: failed to create request: %w", err)
	}

	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-api-key", p.apiKey)
	httpReq.Header.Set("anthropic-version", apiVersion)

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("anthropic: request failed: %w", err)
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
			Provider:   "anthropic",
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
	currentToolIndex := -1
	// Anthropic reports input (and cache) tokens only in message_start and the
	// running output tokens in message_delta, so accumulate across both and emit
	// the merged usage once on EventDone. Reading usage from message_delta alone
	// drops every prompt and cache token.
	var streamUsage langrails.TokenUsage
	var finishReason string
	emitDone := func() {
		for i := range pendingToolCalls {
			ch <- langrails.StreamEvent{Type: langrails.EventToolCall, ToolCall: &pendingToolCalls[i]}
		}
		usage := streamUsage
		ch <- langrails.StreamEvent{Type: langrails.EventDone, Usage: &usage, FinishReason: finishReason}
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

		var se streamEvent
		if err := json.Unmarshal([]byte(event.Data), &se); err != nil {
			continue // Skip unparseable events
		}

		switch se.Type {
		case "content_block_start":
			if se.ContentBlock != nil && se.ContentBlock.Type == "tool_use" {
				currentToolIndex++
				pendingToolCalls = append(pendingToolCalls, langrails.ToolCall{
					ID:   se.ContentBlock.ID,
					Name: se.ContentBlock.Name,
				})
				ch <- langrails.StreamEvent{
					Type: langrails.EventToolCallDelta,
					ToolCallDelta: &langrails.ToolCallDelta{
						Index: currentToolIndex,
						ID:    se.ContentBlock.ID,
						Name:  se.ContentBlock.Name,
					},
				}
			}

		case "content_block_delta":
			if se.Delta == nil {
				continue
			}
			switch se.Delta.Type {
			case "thinking_delta":
				if se.Delta.Thinking != "" {
					ch <- langrails.StreamEvent{
						Type:      langrails.EventReasoning,
						Reasoning: se.Delta.Thinking,
					}
				}
			case "text_delta":
				if se.Delta.Text != "" {
					ch <- langrails.StreamEvent{
						Type:    langrails.EventContent,
						Content: se.Delta.Text,
					}
				}
			case "input_json_delta":
				if currentToolIndex >= 0 && currentToolIndex < len(pendingToolCalls) {
					pendingToolCalls[currentToolIndex].Arguments += se.Delta.PartialJSON
					if se.Delta.PartialJSON != "" {
						ch <- langrails.StreamEvent{
							Type: langrails.EventToolCallDelta,
							ToolCallDelta: &langrails.ToolCallDelta{
								Index:     currentToolIndex,
								Arguments: se.Delta.PartialJSON,
							},
						}
					}
				}
			}

		case "message_start":
			if se.Message != nil && se.Message.Usage != nil {
				streamUsage.PromptTokens = se.Message.Usage.InputTokens
				streamUsage.CachedTokens = se.Message.Usage.CacheReadInputTokens
				streamUsage.CacheCreationTokens = se.Message.Usage.CacheCreationInputTokens
			}

		case "message_delta":
			if se.Usage != nil {
				// message_delta reports the running output count (and, when the
				// provider repeats them, input/cache). Keep the prompt/cache totals
				// from message_start unless this delta restates them.
				streamUsage.CompletionTokens = se.Usage.OutputTokens
				if se.Usage.InputTokens > 0 {
					streamUsage.PromptTokens = se.Usage.InputTokens
				}
				if se.Usage.CacheReadInputTokens > 0 {
					streamUsage.CachedTokens = se.Usage.CacheReadInputTokens
				}
				if se.Usage.CacheCreationInputTokens > 0 {
					streamUsage.CacheCreationTokens = se.Usage.CacheCreationInputTokens
				}
			}
			if se.Delta != nil && se.Delta.StopReason != "" {
				finishReason = se.Delta.StopReason
			}

		case "message_stop":
			streamUsage.TotalTokens = streamUsage.PromptTokens + streamUsage.CompletionTokens
			emitDone()
			return
		}
	}

	if err := reader.Err(); err != nil {
		ch <- langrails.StreamEvent{
			Type:  langrails.EventError,
			Error: fmt.Errorf("anthropic: stream read error: %w", err),
		}
		return
	}

	streamUsage.TotalTokens = streamUsage.PromptTokens + streamUsage.CompletionTokens
	emitDone()
}

func (p *Provider) buildRequestBody(req *langrails.CompletionRequest, stream bool) ([]byte, error) {
	if err := mediautil.CheckParts("anthropic", req, mediaSupport); err != nil {
		return nil, err
	}
	maxTokens := defaultMaxTokens
	if req.MaxTokens != nil {
		maxTokens = *req.MaxTokens
	}

	r := request{
		Model:     req.Model,
		Messages:  convertMessages(req),
		MaxTokens: maxTokens,
		Stream:    stream,
	}

	if req.SystemPrompt != "" {
		r.System = req.SystemPrompt
	}
	if req.Temperature != nil {
		r.Temperature = req.Temperature
	}
	if req.TopP != nil {
		r.TopP = req.TopP
	}
	if req.TopK != nil {
		r.TopK = req.TopK
	}
	if len(req.Stop) > 0 {
		r.Stop = req.Stop
	}

	// Extended thinking. Enabled by ReasoningEffort or ReasoningBudget.
	// Budget precedence: explicit ReasoningBudget > effort-derived budget > default.
	if req.ReasoningBudget != nil || req.ReasoningEffort.Requested() {
		budget := 10000 // default
		if req.ReasoningBudget != nil {
			budget = *req.ReasoningBudget
		} else if b := req.ReasoningEffort.BudgetTokens(); b > 0 {
			budget = b
		}
		r.Thinking = &thinking{Type: "enabled", BudgetTokens: budget}
	}

	if len(req.Tools) > 0 {
		r.Tools = convertTools(req.Tools)
	}

	// Structured output: define schema as a tool and force the model to use it.
	// Structured output takes precedence over a user-supplied ToolChoice.
	if len(req.OutputSchema) > 0 {
		r.Tools = append(r.Tools, tool{
			Name:        "structured_output",
			Description: "Return the response in the specified JSON schema.",
			InputSchema: req.OutputSchema,
		})
		r.ToolChoice = &toolChoice{Type: "tool", Name: "structured_output"}
	} else if tc := convertToolChoice(req.ToolChoice); tc != nil {
		r.ToolChoice = tc
	}

	// Built-in web search server tool.
	for _, st := range req.ServerTools {
		if st.Type == langrails.ServerToolWebSearch {
			wt := tool{Type: "web_search_20250305", Name: "web_search"}
			if opts := st.WebSearch; opts != nil {
				if opts.MaxUses > 0 {
					wt.MaxUses = opts.MaxUses
				}
				wt.AllowedDomains = opts.AllowedDomains
				wt.BlockedDomains = opts.BlockedDomains
				if opts.UserLocation != "" {
					wt.UserLocation = &userLocation{Type: "approximate", Country: opts.UserLocation}
				}
			}
			r.Tools = append(r.Tools, wt)
		}
	}

	// Prompt caching breakpoints. Anthropic builds the cache key in prefix order
	// tools -> system -> messages, and a cache_control marker caches everything up
	// to and including it. Placing a breakpoint on the last tool and on the system
	// caches those prefixes INDEPENDENTLY of message churn (tool results, new
	// turns, a rewritten summary), so a multi-turn tool agent re-reads them
	// instead of re-billing the full prompt every round. A final marker on the
	// last message caches the conversation prefix for the next turn. Three
	// breakpoints, within Anthropic's limit of four.
	if req.CacheControl {
		if n := len(r.Tools); n > 0 {
			r.Tools[n-1].CacheControl = &cacheControl{Type: "ephemeral"}
		}
		if s, ok := r.System.(string); ok && s != "" {
			r.System = []systemBlock{{
				Type:         "text",
				Text:         s,
				CacheControl: &cacheControl{Type: "ephemeral"},
			}}
		}
		if len(r.Messages) > 0 {
			last := &r.Messages[len(r.Messages)-1]
			if len(last.Content) > 0 {
				last.Content[len(last.Content)-1].CacheControl = &cacheControl{Type: "ephemeral"}
			}
		}
	}

	return json.Marshal(r)
}

// convertToolChoice maps the unified ToolChoice to Anthropic's tool_choice.
// Returns nil when no choice is set.
func convertToolChoice(tc *langrails.ToolChoice) *toolChoice {
	if tc == nil {
		return nil
	}
	switch tc.Mode {
	case langrails.ToolChoiceAuto:
		return &toolChoice{Type: "auto"}
	case langrails.ToolChoiceNone:
		return &toolChoice{Type: "none"}
	case langrails.ToolChoiceRequired:
		return &toolChoice{Type: "any"}
	case langrails.ToolChoiceTool:
		return &toolChoice{Type: "tool", Name: tc.Name}
	default:
		return nil
	}
}

func (p *Provider) parseResponse(resp *response) *langrails.CompletionResponse {
	result := &langrails.CompletionResponse{
		Model:        resp.Model,
		FinishReason: resp.StopReason,
		Usage: langrails.TokenUsage{
			PromptTokens:        resp.Usage.InputTokens,
			CompletionTokens:    resp.Usage.OutputTokens,
			TotalTokens:         resp.Usage.InputTokens + resp.Usage.OutputTokens,
			CachedTokens:        resp.Usage.CacheReadInputTokens,
			CacheCreationTokens: resp.Usage.CacheCreationInputTokens,
		},
	}

	for _, block := range resp.Content {
		switch block.Type {
		case "thinking":
			result.Thinking += block.Text
		case "text":
			result.Content += block.Text
			for _, c := range block.Citations {
				result.Citations = append(result.Citations, langrails.Citation{
					URL:     c.URL,
					Title:   c.Title,
					Snippet: c.CitedText,
				})
			}
		case "tool_use":
			args, _ := json.Marshal(block.Input)
			// If this is our structured_output tool, return as content
			if block.Name == "structured_output" {
				result.Content = string(args)
				continue
			}
			result.ToolCalls = append(result.ToolCalls, langrails.ToolCall{
				ID:        block.ID,
				Name:      block.Name,
				Arguments: string(args),
			})
		}
	}

	return result
}

func convertMessages(req *langrails.CompletionRequest) []message {
	var msgs []message

	for _, m := range req.Messages {
		switch m.Role {
		case "tool":
			// Tool results in Anthropic are user messages with tool_result blocks
			msgs = append(msgs, message{
				Role: "user",
				Content: []contentBlock{
					{
						Type:      "tool_result",
						ToolUseID: m.ToolCallID,
						Content:   m.Content,
					},
				},
			})

		case "assistant":
			var blocks []contentBlock
			if m.Content != "" {
				blocks = append(blocks, contentBlock{
					Type: "text",
					Text: m.Content,
				})
			}
			for _, tc := range m.ToolCalls {
				var input json.RawMessage
				_ = json.Unmarshal([]byte(tc.Arguments), &input)
				blocks = append(blocks, contentBlock{
					Type:  "tool_use",
					ID:    tc.ID,
					Name:  tc.Name,
					Input: input,
				})
			}
			msgs = append(msgs, message{
				Role:    "assistant",
				Content: blocks,
			})

		default:
			msgs = append(msgs, message{
				Role:    string(m.Role),
				Content: convertContentParts(m),
			})
		}
	}

	return msgs
}

// convertContentParts builds Anthropic content blocks from a message, handling
// multimodal image parts. Falls back to a single text block when no parts are set.
func convertContentParts(m langrails.Message) []contentBlock {
	if len(m.ContentParts) == 0 {
		return []contentBlock{{Type: "text", Text: m.Content}}
	}
	var blocks []contentBlock
	for _, part := range m.ContentParts {
		switch part.Type {
		case "image":
			mt, data, url, isB64 := mediautil.ParseImageURL(part.ImageURL)
			if isB64 {
				blocks = append(blocks, contentBlock{Type: "image", Source: &imageSource{
					Type: "base64", MediaType: mt, Data: data,
				}})
			} else {
				blocks = append(blocks, contentBlock{Type: "image", Source: &imageSource{
					Type: "url", URL: url,
				}})
			}
		case langrails.ContentDocument:
			blocks = append(blocks, documentBlock(part))
		default:
			blocks = append(blocks, contentBlock{Type: "text", Text: part.Text})
		}
	}
	return blocks
}

// mediaSupport: Anthropic takes documents (PDF, plain text) inline or by
// URL, and has no audio input.
var mediaSupport = mediautil.Support{DocumentData: true, DocumentURL: true}

// documentBlock builds a document block. Plain-text documents use the
// "text" source, which takes the text itself rather than base64.
func documentBlock(p langrails.ContentPart) contentBlock {
	b := contentBlock{Type: "document", Title: p.Filename}
	switch {
	case p.Data == "":
		b.Source = &imageSource{Type: "url", URL: p.URL}
	case strings.HasPrefix(p.MediaType, "text/"):
		b.Source = &imageSource{Type: "text", MediaType: "text/plain", Data: mediautil.DecodeText(p.Data)}
	default:
		b.Source = &imageSource{Type: "base64", MediaType: p.MediaType, Data: p.Data}
	}
	return b
}

func convertTools(tools []langrails.ToolDefinition) []tool {
	result := make([]tool, len(tools))
	for i, t := range tools {
		result[i] = tool{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: t.Parameters,
		}
	}
	return result
}
