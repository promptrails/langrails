package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/promptrails/langrails"
)

func batchReq(id, prompt string) langrails.BatchRequest {
	return langrails.BatchRequest{
		CustomID: id,
		Request: &langrails.CompletionRequest{
			Model:    "gpt-4o",
			Messages: []langrails.Message{{Role: langrails.RoleUser, Content: prompt}},
		},
	}
}

func TestCreateBatchUploadsJSONLAndSubmits(t *testing.T) {
	var uploadedJSONL string
	var submitted map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = r.ParseMultipartForm(1 << 20)
			if r.FormValue("purpose") != "batch" {
				t.Errorf("purpose = %q", r.FormValue("purpose"))
			}
			f, _, _ := r.FormFile("file")
			b, _ := io.ReadAll(f)
			uploadedJSONL = string(b)
			_, _ = w.Write([]byte(`{"id":"file-in","purpose":"batch"}`))
		case "/batches":
			_ = json.NewDecoder(r.Body).Decode(&submitted)
			_, _ = w.Write([]byte(`{"id":"batch-1","status":"validating","request_counts":{"total":2}}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	p := New("sk-key", WithBaseURL(server.URL))
	batch, err := p.CreateBatch(context.Background(), []langrails.BatchRequest{
		batchReq("a", "hi"), batchReq("b", "yo"),
	})
	if err != nil {
		t.Fatalf("CreateBatch: %v", err)
	}
	if batch.ID != "batch-1" || batch.State != langrails.BatchValidating || batch.Total != 2 {
		t.Errorf("unexpected batch: %+v", batch)
	}
	if submitted["input_file_id"] != "file-in" || submitted["endpoint"] != batchEndpoint {
		t.Errorf("submit body = %+v", submitted)
	}
	lines := strings.Split(strings.TrimSpace(uploadedJSONL), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 JSONL lines, got %d: %q", len(lines), uploadedJSONL)
	}
	var first batchLine
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("line 0 not JSON: %v", err)
	}
	if first.CustomID != "a" || first.Method != "POST" || first.URL != batchEndpoint {
		t.Errorf("line 0 = %+v", first)
	}
	if !strings.Contains(string(first.Body), `"gpt-4o"`) {
		t.Errorf("line 0 body missing model: %s", first.Body)
	}
}

func TestCreateBatchRejectsBadInput(t *testing.T) {
	p := New("sk-key", WithBaseURL("http://unused"))
	ctx := context.Background()
	if _, err := p.CreateBatch(ctx, nil); err == nil {
		t.Error("empty batch should error")
	}
	if _, err := p.CreateBatch(ctx, []langrails.BatchRequest{{Request: batchReq("", "x").Request}}); err == nil {
		t.Error("missing custom_id should error")
	}
	dup := []langrails.BatchRequest{batchReq("a", "x"), batchReq("a", "y")}
	if _, err := p.CreateBatch(ctx, dup); err == nil {
		t.Error("duplicate custom_id should error")
	}
}

func TestBatchResultsParsesOutputAndErrors(t *testing.T) {
	output := `{"custom_id":"a","response":{"status_code":200,"body":{"id":"x","choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}]}}}`
	errLines := `{"custom_id":"b","error":{"message":"bad request"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/batches/batch-1":
			_, _ = w.Write([]byte(`{"id":"batch-1","status":"completed","output_file_id":"file-out","error_file_id":"file-err","request_counts":{"total":2,"completed":1,"failed":1}}`))
		case "/files/file-out/content":
			_, _ = w.Write([]byte(output))
		case "/files/file-err/content":
			_, _ = w.Write([]byte(errLines))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	p := New("sk-key", WithBaseURL(server.URL))
	results, err := p.BatchResults(context.Background(), "batch-1")
	if err != nil {
		t.Fatalf("BatchResults: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	byID := map[string]langrails.BatchResult{}
	for _, r := range results {
		byID[r.CustomID] = r
	}
	if a := byID["a"]; a.Error != nil || a.Response == nil || a.Response.Content != "hello" {
		t.Errorf("result a = %+v (resp %+v)", a, a.Response)
	}
	if b := byID["b"]; b.Error == nil || !strings.Contains(b.Error.Error(), "bad request") {
		t.Errorf("result b should carry the error, got %+v", b)
	}
}

func TestGetBatchMapsStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"batch-1","status":"in_progress","request_counts":{"total":5,"completed":3}}`))
	}))
	defer server.Close()
	p := New("sk-key", WithBaseURL(server.URL))
	b, err := p.GetBatch(context.Background(), "batch-1")
	if err != nil || b.State != langrails.BatchInProgress || b.Completed != 3 {
		t.Fatalf("GetBatch: %v %+v", err, b)
	}
	if b.State.Terminal() {
		t.Error("in_progress must not be terminal")
	}
}

func TestCancelBatch(t *testing.T) {
	var hit string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = r.Method + " " + r.URL.Path
		_, _ = w.Write([]byte(`{"id":"batch-1","status":"cancelling"}`))
	}))
	defer server.Close()
	p := New("sk-key", WithBaseURL(server.URL))
	if err := p.CancelBatch(context.Background(), "batch-1"); err != nil {
		t.Fatalf("CancelBatch: %v", err)
	}
	if hit != "POST /batches/batch-1/cancel" {
		t.Errorf("hit = %q", hit)
	}
}

func TestBatchRequiresChatAPI(t *testing.T) {
	p := New("sk-key", WithBaseURL("https://x/v1/responses"), WithResponsesAPI())
	if _, err := p.CreateBatch(context.Background(), []langrails.BatchRequest{batchReq("a", "x")}); err == nil {
		t.Error("batch on the Responses API should error")
	}
}
