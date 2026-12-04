package gemini

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/promptrails/langrails"
)

func TestUploadFileResumable(t *testing.T) {
	var startCmd, finalizeCmd, headerLen, headerType, uploadedBody string
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/upload/files":
			startCmd = r.Header.Get("X-Goog-Upload-Command")
			headerLen = r.Header.Get("X-Goog-Upload-Header-Content-Length")
			headerType = r.Header.Get("X-Goog-Upload-Header-Content-Type")
			w.Header().Set("X-Goog-Upload-URL", server.URL+"/upload-session")
			w.WriteHeader(http.StatusOK)
		case "/upload-session":
			finalizeCmd = r.Header.Get("X-Goog-Upload-Command")
			b, _ := io.ReadAll(r.Body)
			uploadedBody = string(b)
			_, _ = w.Write([]byte(`{"file":{"name":"files/abc","displayName":"d.txt","mimeType":"text/plain","sizeBytes":"5","uri":"https://x/files/abc","state":"ACTIVE","createTime":"2026-01-02T03:04:05Z"}}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	p := New("key", WithBaseURL(server.URL))
	f, err := p.UploadFile(context.Background(), "d.txt", strings.NewReader("hello"), langrails.FilePurposeUserData)
	if err != nil {
		t.Fatalf("UploadFile: %v", err)
	}
	if startCmd != "start" || headerLen != "5" || !strings.HasPrefix(headerType, "text/plain") {
		t.Errorf("start: cmd=%q len=%q type=%q", startCmd, headerLen, headerType)
	}
	if finalizeCmd != "upload, finalize" || uploadedBody != "hello" {
		t.Errorf("finalize: cmd=%q body=%q", finalizeCmd, uploadedBody)
	}
	if f.ID != "files/abc" || f.Bytes != 5 || f.URI != "https://x/files/abc" || f.MIMEType != "text/plain" {
		t.Errorf("unexpected file: %+v", f)
	}
	if f.CreatedAt.IsZero() {
		t.Error("createTime not parsed")
	}
}

func TestFilesGetListDeleteSendKey(t *testing.T) {
	var deleted bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("key") != "key" {
			t.Errorf("missing key on %s", r.URL.Path)
		}
		switch {
		case r.URL.Path == "/files" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"files":[{"name":"files/a"},{"name":"files/b"}]}`))
		case r.URL.Path == "/files/a" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"name":"files/a","sizeBytes":"7"}`))
		case r.URL.Path == "/files/a" && r.Method == http.MethodDelete:
			deleted = true
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	p := New("key", WithBaseURL(server.URL))
	ctx := context.Background()

	list, err := p.ListFiles(ctx)
	if err != nil || len(list) != 2 || list[1].ID != "files/b" {
		t.Fatalf("ListFiles: %v %+v", err, list)
	}
	f, err := p.GetFile(ctx, "files/a")
	if err != nil || f.Bytes != 7 {
		t.Fatalf("GetFile: %v %+v", err, f)
	}
	if err := p.DeleteFile(ctx, "files/a"); err != nil || !deleted {
		t.Fatalf("DeleteFile: %v deleted=%v", err, deleted)
	}
}

func TestListFilesFollowsPagination(t *testing.T) {
	var pages int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		if r.URL.Query().Get("pageToken") == "" {
			_, _ = w.Write([]byte(`{"files":[{"name":"files/a"}],"nextPageToken":"p2"}`))
		} else {
			_, _ = w.Write([]byte(`{"files":[{"name":"files/b"}]}`))
		}
	}))
	defer server.Close()
	p := New("key", WithBaseURL(server.URL))
	list, err := p.ListFiles(context.Background())
	if err != nil || len(list) != 2 || list[0].ID != "files/a" || list[1].ID != "files/b" {
		t.Fatalf("ListFiles across pages: %v %+v", err, list)
	}
	if pages != 2 {
		t.Errorf("expected 2 page fetches, got %d", pages)
	}
}

func TestDownloadFileUnsupported(t *testing.T) {
	p := New("key")
	if _, err := p.DownloadFile(context.Background(), "files/a"); err == nil {
		t.Error("DownloadFile should report it is unsupported")
	}
}
