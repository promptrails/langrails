package langrails

import (
	"context"
	"io"
	"time"
)

// FilePurpose is what an uploaded file is for. Providers accept different
// purposes; the ones below are the values LangRails itself uses. Pass a
// provider-specific purpose as a plain string when you need one the constants
// do not cover.
type FilePurpose string

const (
	// FilePurposeBatch marks a JSONL file of requests for the Batch API.
	FilePurposeBatch FilePurpose = "batch"

	// FilePurposeUserData marks a file used as model input (a document or
	// image referenced from a message).
	FilePurposeUserData FilePurpose = "user_data"
)

// File is an uploaded file, as the provider reports it. Fields a provider does
// not return are left zero.
type File struct {
	// ID is the provider's handle for the file, used to reference, download
	// or delete it.
	ID string

	// Filename is the name the file was uploaded under.
	Filename string

	// Bytes is the file's size, or 0 when the provider does not report it.
	Bytes int64

	// Purpose is what the file was uploaded for.
	Purpose FilePurpose

	// MIMEType is the file's media type, when the provider reports it
	// (Gemini does; OpenAI and Anthropic may not).
	MIMEType string

	// URI is how a message references the file, for providers that reference
	// uploaded files by URI rather than by ID. Gemini sets it; OpenAI and
	// Anthropic leave it empty (they reference files by ID).
	URI string

	// CreatedAt is when the provider stored the file, when reported.
	CreatedAt time.Time
}

// FileStore is a provider that can store files — upload a file, look it up,
// download its contents, list what is stored and delete it. The provider
// packages that support it (openai, anthropic, gemini) implement it on their
// Provider; type-assert to reach it:
//
//	if fs, ok := any(provider).(langrails.FileStore); ok {
//	    f, err := fs.UploadFile(ctx, "data.jsonl", r, langrails.FilePurposeBatch)
//	}
//
// It is separate from [Provider] because not every provider offers file
// storage, and the ones that do differ in what a file may be used for.
type FileStore interface {
	// UploadFile stores content under filename for the given purpose and
	// returns the stored file.
	UploadFile(ctx context.Context, filename string, content io.Reader, purpose FilePurpose) (*File, error)

	// GetFile returns the file's metadata.
	GetFile(ctx context.Context, id string) (*File, error)

	// DownloadFile returns the file's contents. Providers only allow this
	// for files they generated (such as Batch output) or files uploaded for
	// certain purposes.
	DownloadFile(ctx context.Context, id string) ([]byte, error)

	// ListFiles returns the stored files.
	ListFiles(ctx context.Context) ([]File, error)

	// DeleteFile removes a stored file.
	DeleteFile(ctx context.Context, id string) error
}
