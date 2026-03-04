package agent

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// StreamIdleTimeoutError is returned when an SSE stream receives no data
// for longer than the configured idle timeout, indicating a likely dead
// connection.
type StreamIdleTimeoutError struct {
	IdleTimeout time.Duration
}

func (e *StreamIdleTimeoutError) Error() string {
	return fmt.Sprintf("LLM stream idle timeout: no data received for %s", e.IdleTimeout)
}

// idleTimeoutTransport wraps an http.RoundTripper and adds idle timeout
// detection to SSE streaming responses. If no data is received for the
// configured duration, the response body is closed and a
// StreamIdleTimeoutError is surfaced on the next Read.
type idleTimeoutTransport struct {
	inner       http.RoundTripper
	idleTimeout time.Duration
}

func (t *idleTimeoutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.inner.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if t.idleTimeout <= 0 {
		return resp, nil
	}
	if isStreamingResponse(resp) {
		resp.Body = &idleTimeoutReader{
			inner:       resp.Body,
			idleTimeout: t.idleTimeout,
		}
	}
	return resp, nil
}

// isStreamingResponse returns true if the response looks like an SSE or
// streaming response that should be monitored for idle timeouts.
func isStreamingResponse(resp *http.Response) bool {
	ct := resp.Header.Get("Content-Type")
	if strings.Contains(ct, "text/event-stream") ||
		strings.Contains(ct, "application/x-ndjson") {
		return true
	}
	// Some providers use chunked transfer encoding without the SSE
	// content type header.
	for _, v := range resp.TransferEncoding {
		if strings.EqualFold(v, "chunked") {
			return true
		}
	}
	return false
}

// idleTimeoutReader wraps an io.ReadCloser and returns a
// StreamIdleTimeoutError if a Read blocks for longer than the idle timeout.
// On timeout the underlying reader is closed to unblock the pending read
// goroutine and prevent leaks.
type idleTimeoutReader struct {
	inner       io.ReadCloser
	idleTimeout time.Duration
	closeOnce   sync.Once
	closed      bool
}

type readResult struct {
	n   int
	err error
}

func (r *idleTimeoutReader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, &StreamIdleTimeoutError{IdleTimeout: r.idleTimeout}
	}

	ch := make(chan readResult, 1)
	go func() {
		n, err := r.inner.Read(p)
		ch <- readResult{n: n, err: err}
	}()

	timer := time.NewTimer(r.idleTimeout)
	defer timer.Stop()

	select {
	case res := <-ch:
		return res.n, res.err
	case <-timer.C:
		// Close the underlying reader to unblock the goroutine.
		r.close()
		return 0, &StreamIdleTimeoutError{IdleTimeout: r.idleTimeout}
	}
}

func (r *idleTimeoutReader) Close() error {
	return r.close()
}

func (r *idleTimeoutReader) close() error {
	var err error
	r.closeOnce.Do(func() {
		r.closed = true
		err = r.inner.Close()
	})
	return err
}
