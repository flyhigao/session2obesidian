package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// ErrAuth marks a WebDAV authentication/authorization failure. Such failures
// are not retried.
var ErrAuth = errors.New("webdav authentication failed")

// HTTPError describes a non-success WebDAV response.
type HTTPError struct {
	Method     string
	URL        string
	StatusCode int
	Body       string
	Retryable  bool
}

func (e *HTTPError) Error() string {
	msg := fmt.Sprintf("%s %s: HTTP %d", e.Method, e.URL, e.StatusCode)
	if e.Body != "" {
		msg += ": " + e.Body
	}
	return msg
}

// IsAuthError reports whether err is a WebDAV 401/403 authentication error.
func IsAuthError(err error) bool {
	return errors.Is(err, ErrAuth)
}

// Uploader uploads completed bundles with WebDAV PUT .part -> MOVE final.
type Uploader struct {
	BaseURL     string
	Username    string
	Token       string
	Client      *http.Client
	MaxAttempts int
	RetryDelay  time.Duration
}

// NewUploader builds an Uploader from config and a resolved token.
func NewUploader(cfg *Config, token string, client *http.Client) *Uploader {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Minute}
	}
	return &Uploader{
		BaseURL:     cfg.WebDAVURL,
		Username:    cfg.Username,
		Token:       token,
		Client:      client,
		MaxAttempts: 4,
		RetryDelay:  500 * time.Millisecond,
	}
}

// Upload uploads one cached bundle to the inbox. It retries transient network
// and 408/429/5xx errors, never retries 401/403, and returns only after the
// MOVE to the final .tar.gz name succeeds.
func (u *Uploader) Upload(ctx context.Context, bundlePath, bundleName string) error {
	if u == nil || u.Client == nil {
		return errors.New("uploader is not configured")
	}
	if bundleName == "" || strings.ContainsAny(bundleName, `/\`) || strings.Contains(bundleName, "..") {
		return fmt.Errorf("invalid bundle name %q", bundleName)
	}
	if !strings.HasSuffix(bundleName, ".tar.gz") {
		return fmt.Errorf("invalid bundle name %q: must end in .tar.gz", bundleName)
	}
	attempts := u.MaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := u.uploadOnce(ctx, bundlePath, bundleName)
		if err == nil {
			return nil
		}
		lastErr = err
		if IsAuthError(err) || !isRetryableUploadError(err) || attempt == attempts {
			return err
		}
		delay := u.RetryDelay
		if delay <= 0 {
			delay = time.Millisecond
		}
		if attempt > 1 {
			delay *= time.Duration(1 << (attempt - 1))
			if delay > 30*time.Second || delay <= 0 {
				delay = 30 * time.Second
			}
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return lastErr
}

func (u *Uploader) uploadOnce(ctx context.Context, bundlePath, bundleName string) error {
	f, err := os.Open(bundlePath)
	if err != nil {
		return fmt.Errorf("open cached bundle: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat cached bundle: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("cached bundle %q is not a regular file", bundlePath)
	}
	base := strings.TrimRight(u.BaseURL, "/") + "/"
	finalURL := base + url.PathEscape(bundleName)
	partURL := base + url.PathEscape(bundleName+".part")

	// Wrap the file so net/http closes the no-op wrapper instead of the
	// underlying *os.File; uploadOnce closes the file itself before MOVE.
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, partURL, io.NopCloser(f))
	if err != nil {
		return fmt.Errorf("build PUT request: %w", err)
	}
	req.ContentLength = info.Size()
	req.Header.Set("Content-Type", "application/gzip")
	req.SetBasicAuth(u.Username, u.Token)
	resp, err := u.Client.Do(req)
	if err != nil {
		return fmt.Errorf("PUT %s: %w", partURL, err)
	}
	body := readBodySnippet(resp.Body)
	_ = resp.Body.Close()
	if err := f.Close(); err != nil {
		return fmt.Errorf("close cached bundle: %w", err)
	}
	if !successStatus(resp.StatusCode) {
		return responseError(http.MethodPut, partURL, resp.StatusCode, body)
	}

	moveReq, err := http.NewRequestWithContext(ctx, "MOVE", partURL, http.NoBody)
	if err != nil {
		return fmt.Errorf("build MOVE request: %w", err)
	}
	moveReq.Header.Set("Destination", finalURL)
	moveReq.Header.Set("Overwrite", "T")
	moveReq.SetBasicAuth(u.Username, u.Token)
	moveResp, err := u.Client.Do(moveReq)
	if err != nil {
		return fmt.Errorf("MOVE %s: %w", partURL, err)
	}
	moveBody := readBodySnippet(moveResp.Body)
	_ = moveResp.Body.Close()
	if !successStatus(moveResp.StatusCode) {
		return responseError("MOVE", partURL, moveResp.StatusCode, moveBody)
	}
	return nil
}

func successStatus(code int) bool {
	return code == http.StatusOK || code == http.StatusCreated || code == http.StatusNoContent
}

func responseError(method, rawURL string, status int, body string) error {
	he := &HTTPError{Method: method, URL: rawURL, StatusCode: status, Body: body}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return fmt.Errorf("%w: %v", ErrAuth, he)
	}
	he.Retryable = status == http.StatusRequestTimeout || status == http.StatusTooEarly || status == http.StatusTooManyRequests || status >= 500
	return he
}

func isRetryableUploadError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var he *HTTPError
	if errors.As(err, &he) {
		return he.Retryable
	}
	// Network/transport errors (including a lost MOVE response) are retryable.
	return true
}

func readBodySnippet(r io.ReadCloser) string {
	if r == nil {
		return ""
	}
	data, _ := io.ReadAll(io.LimitReader(r, 4096))
	s := strings.TrimSpace(string(data))
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	if r := []rune(s); len(r) > 512 {
		s = string(r[:512])
	}
	return s
}
