# Files

Some providers let you upload files once and reference them by handle — as model
input (a document or image) or as the input to a [batch](batch.md). langrails
exposes this through one optional capability interface, `FileStore`:

```go
type FileStore interface {
    UploadFile(ctx context.Context, filename string, content io.Reader, purpose FilePurpose) (*File, error)
    GetFile(ctx context.Context, id string) (*File, error)
    DownloadFile(ctx context.Context, id string) ([]byte, error)
    ListFiles(ctx context.Context) ([]File, error)
    DeleteFile(ctx context.Context, id string) error
}
```

It is separate from `Provider` because not every provider offers file storage.
A provider that does implements it on its concrete type; reach it with a type
assertion:

```go
provider := openai.New("sk-...")

fs, ok := any(provider).(langrails.FileStore)
if !ok {
    // this provider has no file storage
}

f, err := fs.UploadFile(ctx, "data.jsonl", reader, langrails.FilePurposeBatch)
// f.ID references the file; delete it with fs.DeleteFile(ctx, f.ID)
```

## The File object

```go
type File struct {
    ID        string      // provider handle, used to reference/download/delete
    Filename  string      // name it was uploaded under
    Bytes     int64       // size, when reported
    Purpose   FilePurpose // what it was uploaded for
    MIMEType  string      // media type, when reported
    URI       string      // reference for providers that use a URI (Gemini)
    CreatedAt time.Time   // when stored, when reported
}
```

`FilePurpose` is a string; the constants `FilePurposeBatch` and
`FilePurposeUserData` cover the common cases, and you can pass any
provider-specific purpose as a plain string.

## Provider support

| Provider | Upload | Download | Reference by | Notes |
|----------|--------|----------|--------------|-------|
| OpenAI | multipart | yes | `ID` | download works for files OpenAI generated (batch output/error) and some upload purposes |
| Anthropic | multipart | generated files only | `ID` | the Files beta header is sent automatically |
| Gemini | resumable | no | `URI` | download is unsupported — reference `File.URI` in a message; `MIMEType` is detected from the filename extension |

In Gemini's Vertex mode the File API is not available (reference Cloud Storage
URIs instead); the `FileStore` methods return an error saying so.

## Download

`DownloadFile` returns a file's raw bytes where the provider serves them back.
OpenAI serves files it generated (such as batch output); Gemini does not serve
file contents at all and reports download unsupported.
