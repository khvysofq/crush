package tools

import (
	"context"
	"errors"
	"fmt"
	"time"

	"charm.land/fantasy"
)

// timeoutTool wraps an AgentTool with a per-call timeout. On timeout it returns
// a tool result message (not an error) so the LLM can decide how to continue.
type timeoutTool struct {
	inner   fantasy.AgentTool
	timeout time.Duration
}

// WrapWithTimeout returns a fantasy.AgentTool that runs inner with the given
// timeout. If the inner Run exceeds the timeout, it returns a success
// ToolResponse with a timeout message instead of an error.
func WrapWithTimeout(inner fantasy.AgentTool, timeout time.Duration) fantasy.AgentTool {
	if timeout <= 0 {
		return inner
	}
	return &timeoutTool{inner: inner, timeout: timeout}
}

func (t *timeoutTool) Info() fantasy.ToolInfo {
	return t.inner.Info()
}

func (t *timeoutTool) Run(ctx context.Context, params fantasy.ToolCall) (fantasy.ToolResponse, error) {
	requestCtx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()
	resp, err := t.inner.Run(requestCtx, params)
	if err != nil && errors.Is(err, context.DeadlineExceeded) {
		msg := fmt.Sprintf("Tool %s timed out after %s. The operation may or may not have completed; consider verifying state before retrying.", t.inner.Info().Name, t.timeout)
		return fantasy.NewTextResponse(msg), nil
	}
	return resp, err
}

func (t *timeoutTool) ProviderOptions() fantasy.ProviderOptions {
	return t.inner.ProviderOptions()
}

func (t *timeoutTool) SetProviderOptions(opts fantasy.ProviderOptions) {
	t.inner.SetProviderOptions(opts)
}
