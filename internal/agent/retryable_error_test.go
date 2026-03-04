package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
)

func TestIsRetryableStreamError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil error",
			err:  nil,
			want: false,
		},
		{
			name: "idle timeout error",
			err:  &StreamIdleTimeoutError{IdleTimeout: 5 * time.Minute},
			want: true,
		},
		{
			name: "wrapped idle timeout error",
			err:  fmt.Errorf("stream failed: %w", &StreamIdleTimeoutError{IdleTimeout: 5 * time.Minute}),
			want: true,
		},
		{
			name: "context deadline exceeded",
			err:  context.DeadlineExceeded,
			want: true,
		},
		{
			name: "wrapped context deadline exceeded",
			err:  fmt.Errorf("operation: %w", context.DeadlineExceeded),
			want: true,
		},
		{
			name: "context canceled",
			err:  context.Canceled,
			want: false,
		},
		{
			name: "provider 500 error",
			err:  &fantasy.ProviderError{StatusCode: 500, Message: "internal server error"},
			want: true,
		},
		{
			name: "provider 502 error",
			err:  &fantasy.ProviderError{StatusCode: 502, Message: "bad gateway"},
			want: true,
		},
		{
			name: "provider 503 error",
			err:  &fantasy.ProviderError{StatusCode: 503, Message: "service unavailable"},
			want: true,
		},
		{
			name: "provider 504 error",
			err:  &fantasy.ProviderError{StatusCode: 504, Message: "gateway timeout"},
			want: true,
		},
		{
			name: "wrapped provider 500 error",
			err:  fmt.Errorf("call failed: %w", &fantasy.ProviderError{StatusCode: 500, Message: "error"}),
			want: true,
		},
		{
			name: "provider 400 error not retryable",
			err:  &fantasy.ProviderError{StatusCode: 400, Message: "bad request"},
			want: false,
		},
		{
			name: "provider 401 error not retryable",
			err:  &fantasy.ProviderError{StatusCode: 401, Message: "unauthorized"},
			want: false,
		},
		{
			name: "provider 429 error not retryable at this layer",
			err:  &fantasy.ProviderError{StatusCode: 429, Message: "rate limited"},
			want: false,
		},
		{
			name: "net.OpError (connection refused)",
			err:  &net.OpError{Op: "dial", Err: errors.New("connection refused")},
			want: true,
		},
		{
			name: "wrapped net error",
			err:  fmt.Errorf("request: %w", &net.OpError{Op: "read", Err: errors.New("reset")}),
			want: true,
		},
		{
			name: "io.ErrUnexpectedEOF",
			err:  io.ErrUnexpectedEOF,
			want: true,
		},
		{
			name: "wrapped io.ErrUnexpectedEOF",
			err:  fmt.Errorf("stream: %w", io.ErrUnexpectedEOF),
			want: true,
		},
		{
			name: "generic error not retryable",
			err:  errors.New("something went wrong"),
			want: false,
		},
		{
			name: "fantasy Error not retryable",
			err:  &fantasy.Error{Message: "invalid argument"},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := isRetryableStreamError(tt.err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestIsContextOverflowError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil error",
			err:  nil,
			want: false,
		},
		{
			name: "generic error",
			err:  errors.New("something went wrong"),
			want: false,
		},
		{
			name: "provider 400 without overflow keywords",
			err:  &fantasy.ProviderError{StatusCode: 400, Message: "bad request"},
			want: false,
		},
		{
			name: "provider 500 with overflow keywords",
			err:  &fantasy.ProviderError{StatusCode: 500, Message: "context length exceeded"},
			want: false,
		},
		{
			name: "provider 429 with overflow keywords",
			err:  &fantasy.ProviderError{StatusCode: 429, Message: "too many tokens"},
			want: false,
		},
		{
			name: "anthropic prompt too long",
			err:  &fantasy.ProviderError{StatusCode: 400, Message: "prompt is too long"},
			want: true,
		},
		{
			name: "openai maximum context length exceeded",
			err:  &fantasy.ProviderError{StatusCode: 400, Message: "maximum context length exceeded"},
			want: true,
		},
		{
			name: "token limit exceeded",
			err:  &fantasy.ProviderError{StatusCode: 400, Message: "token limit exceeded for this model"},
			want: true,
		},
		{
			name: "too many tokens",
			err:  &fantasy.ProviderError{StatusCode: 400, Message: "too many input tokens"},
			want: true,
		},
		{
			name: "wrapped overflow error",
			err:  fmt.Errorf("call failed: %w", &fantasy.ProviderError{StatusCode: 400, Message: "maximum context length exceeded"}),
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := isContextOverflowError(tt.err)
			require.Equal(t, tt.want, got)
		})
	}
}
