package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/promptrails/langrails"
)

var _ langrails.FileStore = (*Provider)(nil)

// gmFile is Gemini's File resource.
type gmFile struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	MIMEType    string `json:"mimeType"`
	SizeBytes   string `json:"sizeBytes"`
	CreateTime  string `json:"createTime"`
	URI         string `json:"uri"`
}

func (f gmFile) toFile() langrails.File {
	file := langrails.File{
		ID:       f.Name,
		Filename: f.DisplayName,
		MIMEType: f.MIMEType,
		URI:      f.URI,
		Purpose:  langrails.FilePurposeUserData,
	}
	if n, err := strconv.ParseInt(f.SizeBytes, 10, 64); err == nil {
		file.Bytes = n
	}
	if t, err := time.Parse(time.RFC3339, f.CreateTime); err == nil {
		file.CreatedAt = t.UTC()
	}
	return file
}

// filesRoot is the /v1beta root (the parent of /files), derived from the
// configured models base URL. A URL not ending in /models — a test server — is
// used unchanged.
func (p *Provider) filesRoot() string {
	if root, ok := strings.CutSuffix(p.baseURL, "/models"); ok {
		return root
	}
	return strings.TrimRight(p.baseURL, "/")
}

// uploadRoot is the resumable-upload endpoint, which lives under /upload.
func (p *Provider) uploadRoot() string {
	root := p.filesRoot()
	if strings.Contains(root, "/v1beta") {
		return strings.Replace(root, "/v1beta", "/upload/v1beta", 1) + "/files"
	}
	return root + "/upload/files"
}

// withKey appends the API key query parameter the Gemini API authenticates with.
func (p *Provider) withKey(u string) string {
	if p.apiKey == "" {
		return u
	}
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	return u + sep + "key=" + url.QueryEscape(p.apiKey)
}

// UploadFile uploads content with Gemini's resumable upload protocol: a start
// request that returns an upload URL, then a single upload-and-finalize request
// carrying the bytes.
func (p *Provider) UploadFile(ctx context.Context, filename string, content io.Reader, _ langrails.FilePurpose) (*langrails.File, error) {
	if p.isVertex() {
		return nil, errors.New("gemini: the File API is not available in Vertex mode (reference Cloud Storage URIs instead)")
	}
	data, err := io.ReadAll(content)
	if err != nil {
		return nil, fmt.Errorf("gemini: failed to read file: %w", err)
	}
	mimeType := mime.TypeByExtension(filepath.Ext(filename))
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	uploadURL, err := p.startUpload(ctx, filename, mimeType, len(data))
	if err != nil {
		return nil, err
	}
	return p.finalizeUpload(ctx, uploadURL, data)
}

func (p *Provider) startUpload(ctx context.Context, filename, mimeType string, size int) (string, error) {
	meta, _ := json.Marshal(map[string]any{"file": map[string]string{"display_name": filename}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.withKey(p.uploadRoot()), bytes.NewReader(meta))
	if err != nil {
		return "", fmt.Errorf("gemini: failed to create upload request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Goog-Upload-Protocol", "resumable")
	req.Header.Set("X-Goog-Upload-Command", "start")
	req.Header.Set("X-Goog-Upload-Header-Content-Length", strconv.Itoa(size))
	req.Header.Set("X-Goog-Upload-Header-Content-Type", mimeType)

	resp, err := p.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("gemini: upload start failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", p.uploadError(resp)
	}
	uploadURL := resp.Header.Get("X-Goog-Upload-URL")
	if uploadURL == "" {
		return "", errors.New("gemini: upload start returned no upload URL")
	}
	return uploadURL, nil
}

func (p *Provider) finalizeUpload(ctx context.Context, uploadURL string, data []byte) (*langrails.File, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("gemini: failed to create finalize request: %w", err)
	}
	req.Header.Set("Content-Length", strconv.Itoa(len(data)))
	req.Header.Set("X-Goog-Upload-Offset", "0")
	req.Header.Set("X-Goog-Upload-Command", "upload, finalize")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gemini: upload failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, p.uploadError(resp)
	}
	var out struct {
		File gmFile `json:"file"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("gemini: failed to parse upload response: %w", err)
	}
	f := out.File.toFile()
	return &f, nil
}

func (p *Provider) uploadError(resp *http.Response) error {
	raw, _ := io.ReadAll(resp.Body)
	msg := geminiError(raw)
	if msg == "" {
		msg = fmt.Sprintf("status %d", resp.StatusCode)
	}
	return &langrails.APIError{StatusCode: resp.StatusCode, Message: msg, Provider: "gemini"}
}

// GetFile returns a file's metadata. id is the resource name, e.g. "files/abc".
func (p *Provider) GetFile(ctx context.Context, id string) (*langrails.File, error) {
	if p.isVertex() {
		return nil, errVertexFiles
	}
	var out gmFile
	if err := p.getJSON(ctx, p.filesRoot()+"/"+id, &out); err != nil {
		return nil, err
	}
	f := out.toFile()
	return &f, nil
}

// DownloadFile is not supported: Gemini references files by URI and does not
// serve their contents back.
func (p *Provider) DownloadFile(_ context.Context, _ string) ([]byte, error) {
	return nil, errors.New("gemini: downloading file contents is not supported (reference File.URI instead)")
}

// ListFiles returns every stored file, following Gemini's `nextPageToken` so a
// result spanning several pages is not truncated.
func (p *Provider) ListFiles(ctx context.Context) ([]langrails.File, error) {
	if p.isVertex() {
		return nil, errVertexFiles
	}
	var files []langrails.File
	pageToken := ""
	for {
		u := p.filesRoot() + "/files"
		if pageToken != "" {
			u += "?pageToken=" + url.QueryEscape(pageToken)
		}
		var out struct {
			Files         []gmFile `json:"files"`
			NextPageToken string   `json:"nextPageToken"`
		}
		if err := p.getJSON(ctx, u, &out); err != nil {
			return nil, err
		}
		for _, f := range out.Files {
			files = append(files, f.toFile())
		}
		if out.NextPageToken == "" {
			return files, nil
		}
		pageToken = out.NextPageToken
	}
}

// DeleteFile removes a stored file. id is the resource name, e.g. "files/abc".
func (p *Provider) DeleteFile(ctx context.Context, id string) error {
	if p.isVertex() {
		return errVertexFiles
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, p.withKey(p.filesRoot()+"/"+id), nil)
	if err != nil {
		return fmt.Errorf("gemini: failed to create request: %w", err)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("gemini: request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return p.uploadError(resp)
	}
	return nil
}

var errVertexFiles = errors.New("gemini: the File API is not available in Vertex mode")

func (p *Provider) getJSON(ctx context.Context, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.withKey(u), nil)
	if err != nil {
		return fmt.Errorf("gemini: failed to create request: %w", err)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("gemini: request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return p.uploadError(resp)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("gemini: failed to parse response: %w", err)
	}
	return nil
}

// geminiError reads the message from a Gemini error body, {"error":{"message"}}.
func geminiError(body []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	return e.Error.Message
}
