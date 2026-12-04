package anthropic

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/promptrails/langrails"
)

func TestUploadFileSendsBetaAndMultipart(t *testing.T) {
	var beta, apiKey, filename, content string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		beta = r.Header.Get("anthropic-beta")
		apiKey = r.Header.Get("x-api-key")
		_ = r.ParseMultipartForm(1 << 20)
		f, hdr, err := r.FormFile("file")
		if err != nil {
			t.Fatalf("no file: %v", err)
		}
		filename = hdr.Filename
		b, _ := io.ReadAll(f)
		content = string(b)
		_, _ = w.Write([]byte(`{"id":"file_1","filename":"r.pdf","size_bytes":9,"mime_type":"application/pdf","created_at":"2026-01-02T03:04:05Z"}`))
	}))
	defer server.Close()

	p := New("key", WithBaseURL(server.URL))
	f, err := p.UploadFile(context.Background(), "r.pdf", strings.NewReader("some-data"), langrails.FilePurposeUserData)
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if beta != filesBeta || apiKey != "key" {
		t.Errorf("beta=%q apiKey=%q", beta, apiKey)
	}
	if filename != "r.pdf" || content != "some-data" {
		t.Errorf("filename=%q content=%q", filename, content)
	}
	if f.ID != "file_1" || f.Bytes != 9 || f.MIMEType != "application/pdf" || f.CreatedAt.IsZero() {
		t.Errorf("unexpected file: %+v", f)
	}
}

func TestListFilesFollowsPagination(t *testing.T) {
	var pages int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		if r.URL.Query().Get("after_id") == "" {
			_, _ = w.Write([]byte(`{"data":[{"id":"file_1"}],"has_more":true,"last_id":"file_1"}`))
		} else {
			_, _ = w.Write([]byte(`{"data":[{"id":"file_2"}],"has_more":false}`))
		}
	}))
	defer server.Close()
	p := New("key", WithBaseURL(server.URL))
	list, err := p.ListFiles(context.Background())
	if err != nil || len(list) != 2 || list[1].ID != "file_2" {
		t.Fatalf("ListFiles across pages: %v %+v", err, list)
	}
	if pages != 2 {
		t.Errorf("expected 2 page fetches, got %d", pages)
	}
}

func TestFilesListGetDelete(t *testing.T) {
	var deleted bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("anthropic-beta") != filesBeta {
			t.Errorf("missing beta header on %s", r.URL.Path)
		}
		switch {
		case r.URL.Path == "/files" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"data":[{"id":"file_1","filename":"a"},{"id":"file_2","filename":"b"}]}`))
		case r.URL.Path == "/files/file_1" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"id":"file_1","filename":"a","size_bytes":4}`))
		case r.URL.Path == "/files/file_1" && r.Method == http.MethodDelete:
			deleted = true
			_, _ = w.Write([]byte(`{"id":"file_1","type":"file_deleted"}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	p := New("key", WithBaseURL(server.URL))
	ctx := context.Background()

	list, err := p.ListFiles(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListFiles: %v %+v", err, list)
	}
	f, err := p.GetFile(ctx, "file_1")
	if err != nil || f.Bytes != 4 {
		t.Fatalf("GetFile: %v %+v", err, f)
	}
	if err := p.DeleteFile(ctx, "file_1"); err != nil || !deleted {
		t.Fatalf("DeleteFile: %v deleted=%v", err, deleted)
	}
}
