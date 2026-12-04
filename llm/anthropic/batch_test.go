package anthropic

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/promptrails/langrails"
)

func anBatchReq(id, prompt string) langrails.BatchRequest {
	return langrails.BatchRequest{
		CustomID: id,
		Request: &langrails.CompletionRequest{
			Model:    "claude-sonnet-4",
			Messages: []langrails.Message{{Role: langrails.RoleUser, Content: prompt}},
		},
	}
}

func TestCreateBatchInlinesRequestsWithoutStream(t *testing.T) {
	var submitted struct {
		Requests []struct {
			CustomID string         `json:"custom_id"`
			Params   map[string]any `json:"params"`
		} `json:"requests"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/messages/batches" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&submitted)
		_, _ = w.Write([]byte(`{"id":"msgbatch_1","processing_status":"in_progress","request_counts":{"processing":2}}`))
	}))
	defer server.Close()

	p := New("key", WithBaseURL(server.URL))
	b, err := p.CreateBatch(context.Background(), []langrails.BatchRequest{
		anBatchReq("a", "hi"), anBatchReq("b", "yo"),
	})
	if err != nil {
		t.Fatalf("CreateBatch: %v", err)
	}
	if b.ID != "msgbatch_1" || b.State != langrails.BatchInProgress || b.Total != 2 {
		t.Errorf("batch = %+v", b)
	}
	if len(submitted.Requests) != 2 || submitted.Requests[0].CustomID != "a" {
		t.Fatalf("requests = %+v", submitted.Requests)
	}
	params := submitted.Requests[0].Params
	if params["model"] != "claude-sonnet-4" {
		t.Errorf("params model = %v", params["model"])
	}
	if _, ok := params["stream"]; ok {
		t.Error("stream must be stripped from batch params")
	}
}

func TestCreateBatchRejectsBadInput(t *testing.T) {
	p := New("key", WithBaseURL("http://unused"))
	ctx := context.Background()
	if _, err := p.CreateBatch(ctx, nil); err == nil {
		t.Error("empty batch should error")
	}
	dup := []langrails.BatchRequest{anBatchReq("a", "x"), anBatchReq("a", "y")}
	if _, err := p.CreateBatch(ctx, dup); err == nil {
		t.Error("duplicate custom_id should error")
	}
}

func TestGetBatchCountsAndTerminal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"msgbatch_1","processing_status":"ended","request_counts":{"succeeded":3,"errored":1,"expired":1}}`))
	}))
	defer server.Close()
	p := New("key", WithBaseURL(server.URL))
	b, err := p.GetBatch(context.Background(), "msgbatch_1")
	if err != nil {
		t.Fatalf("GetBatch: %v", err)
	}
	if b.State != langrails.BatchCompleted || !b.State.Terminal() {
		t.Errorf("state = %v", b.State)
	}
	if b.Total != 5 || b.Completed != 3 || b.Failed != 2 {
		t.Errorf("counts total=%d completed=%d failed=%d", b.Total, b.Completed, b.Failed)
	}
}

func TestBatchResultsFollowsResultsURL(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/messages/batches/msgbatch_1":
			_, _ = w.Write([]byte(`{"id":"msgbatch_1","processing_status":"ended","results_url":"` + server.URL + `/results","request_counts":{"succeeded":1,"errored":1}}`))
		case "/results":
			_, _ = w.Write([]byte(
				`{"custom_id":"a","result":{"type":"succeeded","message":{"role":"assistant","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn"}}}` + "\n" +
					`{"custom_id":"b","result":{"type":"errored","error":{"type":"error","error":{"type":"invalid_request_error","message":"too long"}}}}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	p := New("key", WithBaseURL(server.URL))
	results, err := p.BatchResults(context.Background(), "msgbatch_1")
	if err != nil {
		t.Fatalf("BatchResults: %v", err)
	}
	byID := map[string]langrails.BatchResult{}
	for _, r := range results {
		byID[r.CustomID] = r
	}
	if a := byID["a"]; a.Error != nil || a.Response == nil || a.Response.Content != "hello" {
		t.Errorf("result a = %+v", a)
	}
	if b := byID["b"]; b.Error == nil || !strings.Contains(b.Error.Error(), "too long") {
		t.Errorf("result b = %+v", b)
	}
}

func TestBatchResultsErrorsWithoutResultsURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"msgbatch_1","processing_status":"in_progress","request_counts":{"processing":1}}`))
	}))
	defer server.Close()
	p := New("key", WithBaseURL(server.URL))
	if _, err := p.BatchResults(context.Background(), "msgbatch_1"); err == nil {
		t.Error("results before the batch ends should error")
	}
}

func TestCancelBatch(t *testing.T) {
	var hit string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = r.Method + " " + r.URL.Path
		_, _ = w.Write([]byte(`{"id":"msgbatch_1","processing_status":"canceling"}`))
	}))
	defer server.Close()
	p := New("key", WithBaseURL(server.URL))
	if err := p.CancelBatch(context.Background(), "msgbatch_1"); err != nil {
		t.Fatalf("CancelBatch: %v", err)
	}
	if hit != "POST /messages/batches/msgbatch_1/cancel" {
		t.Errorf("hit = %q", hit)
	}
}
