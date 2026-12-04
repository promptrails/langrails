// Package httpjson posts JSON to an HTTP API and decodes the JSON reply,
// turning non-2xx responses into *langrails.APIError.
package httpjson

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/promptrails/langrails"
)

// Client posts JSON requests on behalf of one provider.
type Client struct {
	// Provider names the provider in errors.
	Provider string

	// HTTP is the client used for requests.
	HTTP *http.Client

	// Headers are sent with every request.
	Headers map[string]string

	// ErrorMessage extracts a human-readable message from an error body.
	// When nil or when it returns "", the message is "status <code>".
	ErrorMessage func(body []byte) string
}

// Post marshals in, posts it to url and decodes the response into out.
// extra headers are added for this request only.
func (c *Client) Post(ctx context.Context, url string, in, out any, extra map[string]string) error {
	body, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("%s: failed to encode request: %w", c.Provider, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s: failed to create request: %w", c.Provider, err)
	}
	req.Header.Set("Content-Type", "application/json")
	raw, err := c.do(req, extra)
	if err != nil {
		return err
	}
	return c.decode(raw, out)
}

// Get issues a GET and decodes the JSON response into out.
func (c *Client) Get(ctx context.Context, url string, out any, extra map[string]string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("%s: failed to create request: %w", c.Provider, err)
	}
	raw, err := c.do(req, extra)
	if err != nil {
		return err
	}
	return c.decode(raw, out)
}

// Delete issues a DELETE. When out is non-nil the JSON response is decoded
// into it; otherwise the body is discarded.
func (c *Client) Delete(ctx context.Context, url string, out any, extra map[string]string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return fmt.Errorf("%s: failed to create request: %w", c.Provider, err)
	}
	raw, err := c.do(req, extra)
	if err != nil {
		return err
	}
	return c.decode(raw, out)
}

// GetRaw issues a GET and returns the response body without decoding it, for
// endpoints that return a file's contents rather than JSON.
func (c *Client) GetRaw(ctx context.Context, url string, extra map[string]string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: failed to create request: %w", c.Provider, err)
	}
	return c.do(req, extra)
}

// MultipartFile is a file part of a multipart/form-data upload.
type MultipartFile struct {
	Field    string
	Filename string
	Content  io.Reader
}

// PostMultipart posts a multipart/form-data body (form fields plus one file)
// and decodes the JSON response into out. It is what file-upload endpoints
// that do not accept JSON need.
func (c *Client) PostMultipart(ctx context.Context, url string, fields map[string]string, file MultipartFile, out any, extra map[string]string) error {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			return fmt.Errorf("%s: failed to write form field: %w", c.Provider, err)
		}
	}
	if file.Content != nil {
		fw, err := mw.CreateFormFile(file.Field, file.Filename)
		if err != nil {
			return fmt.Errorf("%s: failed to create form file: %w", c.Provider, err)
		}
		if _, err := io.Copy(fw, file.Content); err != nil {
			return fmt.Errorf("%s: failed to write file: %w", c.Provider, err)
		}
	}
	if err := mw.Close(); err != nil {
		return fmt.Errorf("%s: failed to finalize upload: %w", c.Provider, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &body)
	if err != nil {
		return fmt.Errorf("%s: failed to create request: %w", c.Provider, err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	raw, err := c.do(req, extra)
	if err != nil {
		return err
	}
	return c.decode(raw, out)
}

// do applies the client and per-request headers, performs the request, reads
// the body, and turns a non-2xx status into a *langrails.APIError.
func (c *Client) do(req *http.Request, extra map[string]string) ([]byte, error) {
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: request failed: %w", c.Provider, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%s: failed to read response: %w", c.Provider, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := ""
		if c.ErrorMessage != nil {
			msg = c.ErrorMessage(raw)
		}
		if msg == "" {
			msg = fmt.Sprintf("status %d", resp.StatusCode)
		}
		return nil, &langrails.APIError{
			StatusCode: resp.StatusCode,
			Message:    msg,
			Provider:   c.Provider,
			RetryAfter: langrails.RetryAfterFromHeader(resp.Header),
		}
	}
	return raw, nil
}

// decode unmarshals raw into out, treating a nil out as "discard the body".
func (c *Client) decode(raw []byte, out any) error {
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s: failed to parse response: %w", c.Provider, err)
	}
	return nil
}

// OpenAIError reads the message from an OpenAI-style error body,
// {"error": {"message": "..."}}.
func OpenAIError(body []byte) string {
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

// DetailError reads the message from a FastAPI-style error body,
// {"detail": "..."} or {"detail": [{"msg": "..."}]}, falling back to an
// OpenAI-style body.
func DetailError(body []byte) string {
	var e struct {
		Detail json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(body, &e) != nil || len(e.Detail) == 0 {
		return OpenAIError(body)
	}
	var s string
	if json.Unmarshal(e.Detail, &s) == nil {
		return s
	}
	var items []struct {
		Msg string `json:"msg"`
	}
	if json.Unmarshal(e.Detail, &items) == nil && len(items) > 0 {
		msgs := make([]string, 0, len(items))
		for _, it := range items {
			if it.Msg != "" {
				msgs = append(msgs, it.Msg)
			}
		}
		return strings.Join(msgs, "; ")
	}
	return string(e.Detail)
}
