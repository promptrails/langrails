package anthropic

import (
	"context"
	"io"
	"net/url"
	"time"

	"github.com/promptrails/langrails"
	"github.com/promptrails/langrails/internal/httpjson"
)

var _ langrails.FileStore = (*Provider)(nil)

// filesBeta is the beta header the Files API still requires.
const filesBeta = "files-api-2025-04-14"

// anFile is Anthropic's file object.
type anFile struct {
	ID        string `json:"id"`
	Filename  string `json:"filename"`
	SizeBytes int64  `json:"size_bytes"`
	MIMEType  string `json:"mime_type"`
	CreatedAt string `json:"created_at"`
}

func (f anFile) toFile() langrails.File {
	file := langrails.File{
		ID:       f.ID,
		Filename: f.Filename,
		Bytes:    f.SizeBytes,
		MIMEType: f.MIMEType,
		Purpose:  langrails.FilePurposeUserData,
	}
	if t, err := time.Parse(time.RFC3339, f.CreatedAt); err == nil {
		file.CreatedAt = t.UTC()
	}
	return file
}

// filesHeaders adds the Files beta header to every file request.
func filesHeaders() map[string]string {
	return map[string]string{"anthropic-beta": filesBeta}
}

// UploadFile uploads content to the Files API. Anthropic does not take a
// purpose; the argument is accepted for interface parity and ignored.
func (p *Provider) UploadFile(ctx context.Context, filename string, content io.Reader, _ langrails.FilePurpose) (*langrails.File, error) {
	var out anFile
	err := p.rest.PostMultipart(ctx, p.apiRoot+"/files", nil,
		httpjson.MultipartFile{Field: "file", Filename: filename, Content: content},
		&out, filesHeaders())
	if err != nil {
		return nil, err
	}
	f := out.toFile()
	return &f, nil
}

// GetFile returns a file's metadata.
func (p *Provider) GetFile(ctx context.Context, id string) (*langrails.File, error) {
	var out anFile
	if err := p.rest.Get(ctx, p.apiRoot+"/files/"+url.PathEscape(id), &out, filesHeaders()); err != nil {
		return nil, err
	}
	f := out.toFile()
	return &f, nil
}

// DownloadFile returns a file's contents. Anthropic only allows this for files
// it generated (such as code-execution output), not for uploaded files.
func (p *Provider) DownloadFile(ctx context.Context, id string) ([]byte, error) {
	return p.rest.GetRaw(ctx, p.apiRoot+"/files/"+url.PathEscape(id)+"/content", filesHeaders())
}

// ListFiles returns every stored file, following Anthropic's cursor pagination
// (`has_more` + `last_id` / `after_id`) so a multi-page result is not truncated.
func (p *Provider) ListFiles(ctx context.Context) ([]langrails.File, error) {
	var files []langrails.File
	after := ""
	for {
		u := p.apiRoot + "/files"
		if after != "" {
			u += "?after_id=" + url.QueryEscape(after)
		}
		var out struct {
			Data    []anFile `json:"data"`
			HasMore bool     `json:"has_more"`
			LastID  string   `json:"last_id"`
		}
		if err := p.rest.Get(ctx, u, &out, filesHeaders()); err != nil {
			return nil, err
		}
		for _, f := range out.Data {
			files = append(files, f.toFile())
		}
		if !out.HasMore || len(out.Data) == 0 {
			return files, nil
		}
		after = out.LastID
		if after == "" {
			after = out.Data[len(out.Data)-1].ID
		}
	}
}

// DeleteFile removes a stored file.
func (p *Provider) DeleteFile(ctx context.Context, id string) error {
	return p.rest.Delete(ctx, p.apiRoot+"/files/"+url.PathEscape(id), nil, filesHeaders())
}
