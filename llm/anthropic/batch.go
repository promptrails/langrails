package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/promptrails/langrails"
)

var _ langrails.BatchProcessor = (*Provider)(nil)

// anBatchRequest is one request submitted to the Message Batches API.
type anBatchRequest struct {
	CustomID string          `json:"custom_id"`
	Params   json.RawMessage `json:"params"`
}

// anBatch is Anthropic's message batch object.
type anBatch struct {
	ID               string `json:"id"`
	ProcessingStatus string `json:"processing_status"`
	ResultsURL       string `json:"results_url"`
	CreatedAt        string `json:"created_at"`
	RequestCounts    struct {
		Processing int `json:"processing"`
		Succeeded  int `json:"succeeded"`
		Errored    int `json:"errored"`
		Canceled   int `json:"canceled"`
		Expired    int `json:"expired"`
	} `json:"request_counts"`
}

func (b anBatch) toBatch() langrails.Batch {
	var state langrails.BatchState
	switch b.ProcessingStatus {
	case "in_progress":
		state = langrails.BatchInProgress
	case "canceling":
		state = langrails.BatchFinalizing
	case "ended":
		state = langrails.BatchCompleted
	default:
		state = langrails.BatchState(b.ProcessingStatus)
	}
	c := b.RequestCounts
	batch := langrails.Batch{
		ID:        b.ID,
		State:     state,
		Total:     c.Processing + c.Succeeded + c.Errored + c.Canceled + c.Expired,
		Completed: c.Succeeded,
		Failed:    c.Errored + c.Canceled + c.Expired,
	}
	if t, err := time.Parse(time.RFC3339, b.CreatedAt); err == nil {
		batch.CreatedAt = t.UTC()
	}
	return batch
}

// batchHeaders: Message Batches is GA and needs no beta header, only the
// standard version header the rest client already carries.
func (p *Provider) batchURL(suffix string) string {
	return p.apiRoot + "/messages/batches" + suffix
}

// CreateBatch submits the requests inline to the Message Batches API.
// Anthropic carries each request's parameters in the body, so no file upload
// is needed (unlike OpenAI).
func (p *Provider) CreateBatch(ctx context.Context, requests []langrails.BatchRequest) (*langrails.Batch, error) {
	if len(requests) == 0 {
		return nil, errors.New("anthropic: batch needs at least one request")
	}

	wire := make([]anBatchRequest, 0, len(requests))
	seen := make(map[string]bool, len(requests))
	for i, r := range requests {
		if r.CustomID == "" {
			return nil, fmt.Errorf("anthropic: request %d has no custom_id", i)
		}
		if seen[r.CustomID] {
			return nil, fmt.Errorf("anthropic: duplicate custom_id %q", r.CustomID)
		}
		seen[r.CustomID] = true

		body, err := p.BuildRequestBody(r.Request, false)
		if err != nil {
			return nil, fmt.Errorf("anthropic: request %q: %w", r.CustomID, err)
		}
		params, err := stripStream(body)
		if err != nil {
			return nil, fmt.Errorf("anthropic: request %q: %w", r.CustomID, err)
		}
		wire = append(wire, anBatchRequest{CustomID: r.CustomID, Params: params})
	}

	var out anBatch
	if err := p.rest.Post(ctx, p.batchURL(""), map[string]any{"requests": wire}, &out, nil); err != nil {
		return nil, err
	}
	b := out.toBatch()
	return &b, nil
}

// stripStream removes the "stream" field, which the Batches API rejects, from a
// built Messages request body.
func stripStream(body []byte) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	delete(m, "stream")
	return json.Marshal(m)
}

// GetBatch returns a batch's current state and counts.
func (p *Provider) GetBatch(ctx context.Context, id string) (*langrails.Batch, error) {
	out, err := p.getBatchRaw(ctx, id)
	if err != nil {
		return nil, err
	}
	b := out.toBatch()
	return &b, nil
}

func (p *Provider) getBatchRaw(ctx context.Context, id string) (anBatch, error) {
	var out anBatch
	err := p.rest.Get(ctx, p.batchURL("/"+url.PathEscape(id)), &out, nil)
	return out, err
}

// CancelBatch requests cancellation of a batch still in progress.
func (p *Provider) CancelBatch(ctx context.Context, id string) error {
	return p.rest.Post(ctx, p.batchURL("/"+url.PathEscape(id)+"/cancel"), struct{}{}, nil, nil)
}

// anResultLine is one line of the batch's results JSONL stream.
type anResultLine struct {
	CustomID string `json:"custom_id"`
	Result   struct {
		Type    string          `json:"type"`
		Message json.RawMessage `json:"message"`
		Error   json.RawMessage `json:"error"`
	} `json:"result"`
}

// BatchResults fetches the batch's results_url and returns one result per
// request, matched by custom_id. The batch must have ended.
func (p *Provider) BatchResults(ctx context.Context, id string) ([]langrails.BatchResult, error) {
	raw, err := p.getBatchRaw(ctx, id)
	if err != nil {
		return nil, err
	}
	if raw.ResultsURL == "" {
		return nil, fmt.Errorf("anthropic: batch %q has no results yet (status %q)", id, raw.ProcessingStatus)
	}

	content, err := p.rest.GetRaw(ctx, raw.ResultsURL, nil)
	if err != nil {
		return nil, err
	}

	var results []langrails.BatchResult
	for _, l := range bytes.Split(content, []byte("\n")) {
		if len(bytes.TrimSpace(l)) == 0 {
			continue
		}
		var line anResultLine
		if err := json.Unmarshal(l, &line); err != nil {
			return nil, fmt.Errorf("anthropic: failed to parse batch result: %w", err)
		}
		res := langrails.BatchResult{CustomID: line.CustomID}
		switch line.Result.Type {
		case "succeeded":
			resp, perr := p.ParseResponseBody(line.Result.Message)
			if perr != nil {
				res.Error = perr
			} else {
				res.Response = resp
			}
		case "errored":
			res.Error = &langrails.APIError{Provider: "anthropic", Message: anthropicResultError(line.Result.Error)}
		case "canceled":
			res.Error = errors.New("anthropic: request canceled")
		case "expired":
			res.Error = errors.New("anthropic: request expired")
		default:
			res.Error = fmt.Errorf("anthropic: unknown result type %q", line.Result.Type)
		}
		results = append(results, res)
	}
	return results, nil
}

// anthropicResultError pulls a message out of an errored result's nested error
// object, {"type":"error","error":{"message":"..."}}.
func anthropicResultError(raw json.RawMessage) string {
	var e struct {
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil {
		if e.Error.Message != "" {
			return e.Error.Message
		}
		if e.Message != "" {
			return e.Message
		}
	}
	return string(raw)
}
