package openai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/promptrails/langrails"
)

func TestUploadFileSendsMultipart(t *testing.T) {
	var gotPurpose, gotFilename, gotContent, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("not multipart: %v", err)
		}
		gotPurpose = r.FormValue("purpose")
		f, hdr, err := r.FormFile("file")
		if err != nil {
			t.Fatalf("no file part: %v", err)
		}
		gotFilename = hdr.Filename
		b, _ := io.ReadAll(f)
		gotContent = string(b)
		_, _ = w.Write([]byte(`{"id":"file-1","bytes":5,"filename":"d.jsonl","purpose":"batch","created_at":1700000000}`))
	}))
	defer server.Close()

	p := New("sk-key", WithBaseURL(server.URL))
	file, err := p.UploadFile(context.Background(), "d.jsonl", strings.NewReader("hello"), langrails.FilePurposeBatch)
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if gotAuth != "Bearer sk-key" {
		t.Errorf("auth = %q", gotAuth)
	}
	if gotPurpose != "batch" || gotFilename != "d.jsonl" || gotContent != "hello" {
		t.Errorf("purpose=%q filename=%q content=%q", gotPurpose, gotFilename, gotContent)
	}
	if file.ID != "file-1" || file.Bytes != 5 || file.Purpose != langrails.FilePurposeBatch {
		t.Errorf("unexpected file: %+v", file)
	}
	if file.CreatedAt.IsZero() {
		t.Error("created_at not parsed")
	}
}

func TestListFilesFollowsPagination(t *testing.T) {
	var pages int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		if r.URL.Query().Get("after") == "" {
			_, _ = w.Write([]byte(`{"data":[{"id":"file-1"}],"has_more":true,"last_id":"file-1"}`))
		} else {
			_, _ = w.Write([]byte(`{"data":[{"id":"file-2"}],"has_more":false}`))
		}
	}))
	defer server.Close()
	p := New("sk-key", WithBaseURL(server.URL))
	list, err := p.ListFiles(context.Background())
	if err != nil || len(list) != 2 || list[1].ID != "file-2" {
		t.Fatalf("ListFiles across pages: %v %+v", err, list)
	}
	if pages != 2 {
		t.Errorf("expected 2 page fetches, got %d", pages)
	}
}

func TestFileLifecycle(t *testing.T) {
	var deleted string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/files":
			_, _ = w.Write([]byte(`{"data":[{"id":"file-1","filename":"a"},{"id":"file-2","filename":"b"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/files/file-1":
			_, _ = w.Write([]byte(`{"id":"file-1","filename":"a","bytes":3}`))
		case r.Method == http.MethodGet && r.URL.Path == "/files/file-1/content":
			_, _ = w.Write([]byte("raw-bytes"))
		case r.Method == http.MethodDelete && r.URL.Path == "/files/file-1":
			deleted = "file-1"
			_, _ = w.Write([]byte(`{"id":"file-1","deleted":true}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	p := New("sk-key", WithBaseURL(server.URL))
	ctx := context.Background()

	list, err := p.ListFiles(ctx)
	if err != nil || len(list) != 2 || list[1].ID != "file-2" {
		t.Fatalf("ListFiles: %v %+v", err, list)
	}
	f, err := p.GetFile(ctx, "file-1")
	if err != nil || f.Bytes != 3 {
		t.Fatalf("GetFile: %v %+v", err, f)
	}
	content, err := p.DownloadFile(ctx, "file-1")
	if err != nil || string(content) != "raw-bytes" {
		t.Fatalf("DownloadFile: %v %q", err, content)
	}
	if err := p.DeleteFile(ctx, "file-1"); err != nil || deleted != "file-1" {
		t.Fatalf("DeleteFile: %v deleted=%q", err, deleted)
	}
}
