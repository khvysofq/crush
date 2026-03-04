package agent

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestIsStreamingResponse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		contentType string
		transfer    []string
		want        bool
	}{
		{
			name:        "SSE content type",
			contentType: "text/event-stream",
			want:        true,
		},
		{
			name:        "SSE with charset",
			contentType: "text/event-stream; charset=utf-8",
			want:        true,
		},
		{
			name:        "NDJSON content type",
			contentType: "application/x-ndjson",
			want:        true,
		},
		{
			name:        "chunked transfer encoding",
			contentType: "application/json",
			transfer:    []string{"chunked"},
			want:        true,
		},
		{
			name:        "plain JSON response",
			contentType: "application/json",
			want:        false,
		},
		{
			name:        "empty headers",
			contentType: "",
			want:        false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			resp := &http.Response{
				Header:           http.Header{},
				TransferEncoding: tt.transfer,
			}
			if tt.contentType != "" {
				resp.Header.Set("Content-Type", tt.contentType)
			}
			got := isStreamingResponse(resp)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestIdleTimeoutTransport_NonStreaming(t *testing.T) {
	t.Parallel()

	inner := &fakeRoundTripper{
		resp: &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"ok": true}`)),
		},
	}
	transport := &idleTimeoutTransport{
		inner:       inner,
		idleTimeout: 50 * time.Millisecond,
	}

	req, _ := http.NewRequest("POST", "https://api.example.com/v1/chat", nil)
	resp, err := transport.RoundTrip(req)
	require.NoError(t, err)

	// Non-streaming body should NOT be wrapped.
	_, isWrapped := resp.Body.(*idleTimeoutReader)
	require.False(t, isWrapped, "non-streaming response body should not be wrapped")
}

func TestIdleTimeoutTransport_StreamingWrapped(t *testing.T) {
	t.Parallel()

	inner := &fakeRoundTripper{
		resp: &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader("data: hello\n\n")),
		},
	}
	transport := &idleTimeoutTransport{
		inner:       inner,
		idleTimeout: 50 * time.Millisecond,
	}

	req, _ := http.NewRequest("POST", "https://api.example.com/v1/chat", nil)
	resp, err := transport.RoundTrip(req)
	require.NoError(t, err)

	_, isWrapped := resp.Body.(*idleTimeoutReader)
	require.True(t, isWrapped, "streaming response body should be wrapped")
}

func TestIdleTimeoutReader_NormalRead(t *testing.T) {
	t.Parallel()

	data := "data: hello\n\ndata: world\n\n"
	reader := &idleTimeoutReader{
		inner:       io.NopCloser(strings.NewReader(data)),
		idleTimeout: 1 * time.Second,
	}

	buf := make([]byte, 1024)
	n, err := reader.Read(buf)
	require.NoError(t, err)
	require.Equal(t, data, string(buf[:n]))
}

func TestIdleTimeoutReader_TimeoutOnIdle(t *testing.T) {
	t.Parallel()

	// blockingReader never returns data.
	reader := &idleTimeoutReader{
		inner:       io.NopCloser(&blockingReader{}),
		idleTimeout: 50 * time.Millisecond,
	}

	buf := make([]byte, 1024)
	start := time.Now()
	_, err := reader.Read(buf)
	elapsed := time.Since(start)

	var idleErr *StreamIdleTimeoutError
	require.True(t, errors.As(err, &idleErr), "expected StreamIdleTimeoutError, got: %v", err)
	require.GreaterOrEqual(t, elapsed, 50*time.Millisecond)
	require.Less(t, elapsed, 500*time.Millisecond)
}

func TestIdleTimeoutReader_SubsequentReadAfterTimeout(t *testing.T) {
	t.Parallel()

	reader := &idleTimeoutReader{
		inner:       io.NopCloser(&blockingReader{}),
		idleTimeout: 50 * time.Millisecond,
	}

	buf := make([]byte, 1024)
	_, err := reader.Read(buf)
	var idleErr *StreamIdleTimeoutError
	require.True(t, errors.As(err, &idleErr))

	// Subsequent reads should also return the idle timeout error immediately.
	_, err = reader.Read(buf)
	require.True(t, errors.As(err, &idleErr))
}

func TestIdleTimeoutReader_CloseIdempotent(t *testing.T) {
	t.Parallel()

	underlying := &trackingCloser{ReadCloser: io.NopCloser(strings.NewReader("data"))}
	reader := &idleTimeoutReader{
		inner:       underlying,
		idleTimeout: 1 * time.Second,
	}

	require.NoError(t, reader.Close())
	require.NoError(t, reader.Close())
	require.Equal(t, 1, underlying.closeCount, "underlying Close should be called exactly once")
}

func TestIdleTimeoutTransport_ZeroTimeout(t *testing.T) {
	t.Parallel()

	inner := &fakeRoundTripper{
		resp: &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader("data: hello\n\n")),
		},
	}
	transport := &idleTimeoutTransport{
		inner:       inner,
		idleTimeout: 0,
	}

	req, _ := http.NewRequest("POST", "https://api.example.com/v1/chat", nil)
	resp, err := transport.RoundTrip(req)
	require.NoError(t, err)

	_, isWrapped := resp.Body.(*idleTimeoutReader)
	require.False(t, isWrapped, "zero timeout should not wrap the body")
}

// --- test helpers ---

type fakeRoundTripper struct {
	resp *http.Response
	err  error
}

func (f *fakeRoundTripper) RoundTrip(_ *http.Request) (*http.Response, error) {
	return f.resp, f.err
}

// blockingReader blocks forever on Read until the reader is closed.
type blockingReader struct {
	done chan struct{}
}

func (b *blockingReader) Read(_ []byte) (int, error) {
	if b.done == nil {
		b.done = make(chan struct{})
	}
	<-b.done
	return 0, io.ErrClosedPipe
}

type trackingCloser struct {
	io.ReadCloser
	closeCount int
}

func (c *trackingCloser) Close() error {
	c.closeCount++
	return c.ReadCloser.Close()
}
