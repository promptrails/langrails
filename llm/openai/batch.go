package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/promptrails/langrails"
)

// batchEndpoint is the per-request endpoint a batch targets. LangRails batches
// chat completions.
const batchEndpoint = "/v1/chat/completions"

// batchCompletionWindow is how long OpenAI may take to finish a batch.
const batchCompletionWindow = "24h"

// batchLine is one line of the JSONL file submitted to the Batch API.
type batchLine struct {
	CustomID string          `json:"custom_id"`
	Method   string          `json:"method"`
	URL      string          `json:"url"`
	Body     json.RawMessage `json:"body"`
}

// oaBatch is OpenAI's batch object.
type oaBatch struct {
	ID            string `json:"id"`
	Status        string `json:"status"`
	OutputFileID  string `json:"output_file_id"`
	ErrorFileID   string `json:"error_file_id"`
	CreatedAt     int64  `json:"created_at"`
	RequestCounts struct {
		Total     int `json:"total"`
		Completed int `json:"completed"`
		Failed    int `json:"failed"`
	} `json:"request_counts"`
}

// batchStates maps OpenAI's batch status strings to LangRails batch states.
var batchStates = map[string]langrails.BatchState{
	"validating":  langrails.BatchValidating,
	"in_progress": langrails.BatchInProgress,
	"finalizing":  langrails.BatchFinalizing,
	"completed":   langrails.BatchCompleted,
	"failed":      langrails.BatchFailed,
	"expired":     langrails.BatchExpired,
	"cancelling":  langrails.BatchInProgress,
	"cancelled":   langrails.BatchCancelled,
}

func (b oaBatch) toBatch() langrails.Batch {
	state, ok := batchStates[b.Status]
	if !ok {
		state = langrails.BatchState(b.Status)
	}
	batch := langrails.Batch{
		ID:        b.ID,
		State:     state,
		Total:     b.RequestCounts.Total,
		Completed: b.RequestCounts.Completed,
		Failed:    b.RequestCounts.Failed,
	}
	if b.CreatedAt > 0 {
		batch.CreatedAt = time.Unix(b.CreatedAt, 0).UTC()
	}
	return batch
}

// CreateBatch encodes the requests as a JSONL file, uploads it for the Batch
// purpose and submits a batch over it.
func (p *Provider) CreateBatch(ctx context.Context, requests []langrails.BatchRequest) (*langrails.Batch, error) {
	if p.inner == nil {
		return nil, errors.New("openai: batch requires the chat completions API (not the Responses API)")
	}
	if len(requests) == 0 {
		return nil, errors.New("openai: batch needs at least one request")
	}

	var jsonl bytes.Buffer
	seen := make(map[string]bool, len(requests))
	for i, r := range requests {
		if r.CustomID == "" {
			return nil, fmt.Errorf("openai: request %d has no custom_id", i)
		}
		if seen[r.CustomID] {
			return nil, fmt.Errorf("openai: duplicate custom_id %q", r.CustomID)
		}
		seen[r.CustomID] = true

		body, err := p.inner.BuildRequestBody(r.Request, false)
		if err != nil {
			return nil, fmt.Errorf("openai: request %q: %w", r.CustomID, err)
		}
		line, err := json.Marshal(batchLine{
			CustomID: r.CustomID,
			Method:   "POST",
			URL:      batchEndpoint,
			Body:     body,
		})
		if err != nil {
			return nil, fmt.Errorf("openai: request %q: %w", r.CustomID, err)
		}
		jsonl.Write(line)
		jsonl.WriteByte('\n')
	}

	file, err := p.UploadFile(ctx, "batch.jsonl", &jsonl, langrails.FilePurposeBatch)
	if err != nil {
		return nil, err
	}

	var out oaBatch
	err = p.rest.Post(ctx, p.apiRoot+"/batches", map[string]string{
		"input_file_id":     file.ID,
		"endpoint":          batchEndpoint,
		"completion_window": batchCompletionWindow,
	}, &out, nil)
	if err != nil {
		return nil, err
	}
	b := out.toBatch()
	return &b, nil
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

// getBatchRaw fetches the provider's batch object, keeping the output/error
// file IDs that [Provider.GetBatch] does not surface.
func (p *Provider) getBatchRaw(ctx context.Context, id string) (oaBatch, error) {
	var out oaBatch
	err := p.rest.Get(ctx, p.apiRoot+"/batches/"+url.PathEscape(id), &out, nil)
	return out, err
}

// CancelBatch requests cancellation of a batch still in progress.
func (p *Provider) CancelBatch(ctx context.Context, id string) error {
	return p.rest.Post(ctx, p.apiRoot+"/batches/"+url.PathEscape(id)+"/cancel", struct{}{}, nil, nil)
}

// batchResultLine is one line of a batch's output or error JSONL file.
type batchResultLine struct {
	CustomID string `json:"custom_id"`
	Response *struct {
		StatusCode int             `json:"status_code"`
		Body       json.RawMessage `json:"body"`
	} `json:"response"`
	Error json.RawMessage `json:"error"`
}

// BatchResults downloads the batch's output (and error) files and returns one
// result per request, matched by custom_id.
func (p *Provider) BatchResults(ctx context.Context, id string) ([]langrails.BatchResult, error) {
	raw, err := p.getBatchRaw(ctx, id)
	if err != nil {
		return nil, err
	}

	results := make([]langrails.BatchResult, 0, raw.RequestCounts.Total)
	for _, fileID := range []string{raw.OutputFileID, raw.ErrorFileID} {
		if fileID == "" {
			continue
		}
		content, err := p.DownloadFile(ctx, fileID)
		if err != nil {
			return nil, err
		}
		parsed, err := p.parseBatchResults(content)
		if err != nil {
			return nil, err
		}
		results = append(results, parsed...)
	}
	return results, nil
}

func (p *Provider) parseBatchResults(content []byte) ([]langrails.BatchResult, error) {
	var results []langrails.BatchResult
	for _, raw := range bytes.Split(content, []byte("\n")) {
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		var line batchResultLine
		if err := json.Unmarshal(raw, &line); err != nil {
			return nil, fmt.Errorf("openai: failed to parse batch result: %w", err)
		}

		res := langrails.BatchResult{CustomID: line.CustomID}
		switch {
		case line.Response != nil && line.Response.StatusCode >= 200 && line.Response.StatusCode <= 299:
			resp, err := p.inner.ParseResponseBody(line.Response.Body)
			if err != nil {
				res.Error = err
			} else {
				res.Response = resp
			}
		case len(line.Error) > 0 && !bytes.Equal(bytes.TrimSpace(line.Error), []byte("null")):
			res.Error = &langrails.APIError{Provider: "openai", Message: batchErrorMessage(line.Error)}
		case line.Response != nil:
			res.Error = &langrails.APIError{
				Provider:   "openai",
				StatusCode: line.Response.StatusCode,
				Message:    batchErrorMessage(line.Response.Body),
			}
		default:
			res.Error = errors.New("openai: batch result has neither a response nor an error")
		}
		results = append(results, res)
	}
	return results, nil
}

// batchErrorMessage pulls a human-readable message out of a batch error object,
// falling back to its raw JSON.
func batchErrorMessage(raw json.RawMessage) string {
	var e struct {
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil {
		if e.Message != "" {
			return e.Message
		}
		if e.Error.Message != "" {
			return e.Error.Message
		}
	}
	return strings.TrimSpace(string(raw))
}
