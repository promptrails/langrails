package openai

import (
	"context"
	"io"
	"net/url"
	"time"

	"github.com/promptrails/langrails"
	"github.com/promptrails/langrails/internal/httpjson"
)

var (
	_ langrails.FileStore      = (*Provider)(nil)
	_ langrails.BatchProcessor = (*Provider)(nil)
)

// oaFile is OpenAI's file object.
type oaFile struct {
	ID        string `json:"id"`
	Bytes     int64  `json:"bytes"`
	CreatedAt int64  `json:"created_at"`
	Filename  string `json:"filename"`
	Purpose   string `json:"purpose"`
}

func (f oaFile) toFile() langrails.File {
	file := langrails.File{
		ID:       f.ID,
		Filename: f.Filename,
		Bytes:    f.Bytes,
		Purpose:  langrails.FilePurpose(f.Purpose),
	}
	if f.CreatedAt > 0 {
		file.CreatedAt = time.Unix(f.CreatedAt, 0).UTC()
	}
	return file
}

// UploadFile uploads content to the Files API for the given purpose.
func (p *Provider) UploadFile(ctx context.Context, filename string, content io.Reader, purpose langrails.FilePurpose) (*langrails.File, error) {
	var out oaFile
	err := p.rest.PostMultipart(ctx, p.apiRoot+"/files",
		map[string]string{"purpose": string(purpose)},
		httpjson.MultipartFile{Field: "file", Filename: filename, Content: content},
		&out, nil)
	if err != nil {
		return nil, err
	}
	f := out.toFile()
	return &f, nil
}

// GetFile returns a file's metadata.
func (p *Provider) GetFile(ctx context.Context, id string) (*langrails.File, error) {
	var out oaFile
	if err := p.rest.Get(ctx, p.apiRoot+"/files/"+url.PathEscape(id), &out, nil); err != nil {
		return nil, err
	}
	f := out.toFile()
	return &f, nil
}

// DownloadFile returns a file's contents. OpenAI allows this for files it
// generated (such as Batch output and error files) and for some upload
// purposes.
func (p *Provider) DownloadFile(ctx context.Context, id string) ([]byte, error) {
	return p.rest.GetRaw(ctx, p.apiRoot+"/files/"+url.PathEscape(id)+"/content", nil)
}

// ListFiles returns the stored files.
func (p *Provider) ListFiles(ctx context.Context) ([]langrails.File, error) {
	var out struct {
		Data []oaFile `json:"data"`
	}
	if err := p.rest.Get(ctx, p.apiRoot+"/files", &out, nil); err != nil {
		return nil, err
	}
	files := make([]langrails.File, len(out.Data))
	for i, f := range out.Data {
		files[i] = f.toFile()
	}
	return files, nil
}

// DeleteFile removes a stored file.
func (p *Provider) DeleteFile(ctx context.Context, id string) error {
	return p.rest.Delete(ctx, p.apiRoot+"/files/"+url.PathEscape(id), nil, nil)
}
