package agent

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"charm.land/fantasy"

	"github.com/charmbracelet/crush/internal/agent/prompt"
	"github.com/charmbracelet/crush/internal/agent/tools"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/message"
)

//go:embed templates/agent_tool.md
var agentToolDescription []byte

type AgentParams struct {
	Prompt string `json:"prompt" description:"The task for the agent to perform"`
}

const (
	AgentToolName = "agent"

	// maxAgentToolRetries is the maximum number of retry attempts for
	// transient errors (e.g. 429 rate limits) in agent tool calls.
	maxAgentToolRetries = 9

	// maxAgentToolBackoff caps the exponential backoff at 256 seconds.
	maxAgentToolBackoff = 256 * time.Second
)

func (c *coordinator) agentTool(ctx context.Context) (fantasy.AgentTool, error) {
	agentCfg, ok := c.cfg.Agents[config.AgentTask]
	if !ok {
		return nil, errors.New("task agent not configured")
	}
	prompt, err := taskPrompt(prompt.WithWorkingDir(c.cfg.WorkingDir()))
	if err != nil {
		return nil, err
	}

	agent, err := c.buildAgent(ctx, prompt, agentCfg, true)
	if err != nil {
		return nil, err
	}
	return fantasy.NewParallelAgentTool(
		AgentToolName,
		string(agentToolDescription),
		func(ctx context.Context, params AgentParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			if params.Prompt == "" {
				return fantasy.NewTextErrorResponse("prompt is required"), nil
			}

			sessionID := tools.GetSessionFromContext(ctx)
			if sessionID == "" {
				return fantasy.ToolResponse{}, errors.New("session id missing from context")
			}

			agentMessageID := tools.GetMessageFromContext(ctx)
			if agentMessageID == "" {
				return fantasy.ToolResponse{}, errors.New("agent message id missing from context")
			}

			slog.Info("Agent tool waiting for concurrency slot",
				"parent_session", sessionID, "call_id", call.ID)
			if err := c.agentSem.Acquire(ctx, 1); err != nil {
				slog.Warn("Agent tool canceled while waiting for slot",
					"parent_session", sessionID, "call_id", call.ID, "error", err)
				return fantasy.NewTextErrorResponse("agent execution canceled while waiting"), nil
			}
			defer c.agentSem.Release(1)
			slog.Info("Agent tool acquired slot, starting execution",
				"parent_session", sessionID, "call_id", call.ID)

			agentToolSessionID := c.sessions.CreateAgentToolSessionID(agentMessageID, call.ID)
			session, err := c.sessions.CreateTaskSession(ctx, agentToolSessionID, sessionID, "New Agent Session")
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("error creating session: %s", err)
			}
			model := agent.Model()
			maxTokens := model.CatwalkCfg.DefaultMaxTokens
			if model.ModelCfg.MaxTokens != 0 {
				maxTokens = model.ModelCfg.MaxTokens
			}

			providerCfg, ok := c.cfg.Providers.Get(model.ModelCfg.Provider)
			if !ok {
				return fantasy.ToolResponse{}, errors.New("model provider not configured")
			}
			provOpts := getProviderOptions(model, providerCfg)

			agentCall := SessionAgentCall{
				SessionID:        session.ID,
				Prompt:           params.Prompt,
				MaxOutputTokens:  maxTokens,
				ProviderOptions:  provOpts,
				Temperature:      model.ModelCfg.Temperature,
				TopP:             model.ModelCfg.TopP,
				TopK:             model.ModelCfg.TopK,
				FrequencyPenalty: model.ModelCfg.FrequencyPenalty,
				PresencePenalty:  model.ModelCfg.PresencePenalty,
			}

			var result *fantasy.AgentResult
			var attempts int
			for attempts = range maxAgentToolRetries {
				result, err = agent.Run(ctx, agentCall)
				if err == nil {
					break
				}

				if isContextOverflowError(err) {
					slog.Warn("Agent tool context overflow, summarizing",
						"session", session.ID, "attempt", attempts+1)
					if sumErr := agent.Summarize(ctx, session.ID, provOpts); sumErr == nil {
						result, err = agent.Run(ctx, SessionAgentCall{
							SessionID:        session.ID,
							Prompt:           "The previous session was interrupted because the context got too long. Continue and complete the original task based on the summary above.",
							MaxOutputTokens:  maxTokens,
							ProviderOptions:  provOpts,
							Temperature:      model.ModelCfg.Temperature,
							TopP:             model.ModelCfg.TopP,
							TopK:             model.ModelCfg.TopK,
							FrequencyPenalty: model.ModelCfg.FrequencyPenalty,
							PresencePenalty:  model.ModelCfg.PresencePenalty,
						})
						if err == nil {
							break
						}
					}
				}

				if !isRateLimitOrTransientError(err) {
					break
				}
				if ctx.Err() != nil {
					break
				}

				backoff := time.Duration(1<<uint(attempts+1)) * time.Second
				if backoff > maxAgentToolBackoff {
					backoff = maxAgentToolBackoff
				}
				slog.Warn("Agent tool transient error, retrying",
					"attempt", attempts+1,
					"max_attempts", maxAgentToolRetries,
					"backoff", backoff,
					"error", err,
					"session", session.ID)
				select {
				case <-time.After(backoff):
				case <-ctx.Done():
					err = ctx.Err()
				}
			}

			if err != nil {
				c.cleanupOrphanedAssistantMessages(ctx, session.ID, err)
				slog.Warn("Agent tool failed after retries",
					"error", err,
					"session", session.ID,
					"attempts", attempts+1)
				// Return a detailed error so the parent LLM can clearly
				// distinguish a failed sub-agent from a successful one and
				// decide whether to retry with a different approach.
				errMsg := fmt.Sprintf(
					"[AGENT TOOL FAILED] The sub-agent failed to complete "+
						"the task after %d attempt(s). Error: %v. "+
						"The task prompt was: %.200s",
					attempts+1, err, params.Prompt)
				return fantasy.NewTextErrorResponse(errMsg), nil
			}

			slog.Info("Agent tool completed successfully",
				"session", session.ID, "attempts", attempts+1)

			updatedSession, err := c.sessions.Get(ctx, session.ID)
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("error getting session: %s", err)
			}
			parentSession, err := c.sessions.Get(ctx, sessionID)
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("error getting parent session: %s", err)
			}

			parentSession.Cost += updatedSession.Cost

			_, err = c.sessions.Save(ctx, parentSession)
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("error saving parent session: %s", err)
			}
			return fantasy.NewTextResponse(result.Response.Content.Text()), nil
		}), nil
}

// cleanupOrphanedAssistantMessages ensures the last assistant message in
// a sub-agent session has proper finish state so the UI does not show a
// stuck "Thinking..." indicator.
func (c *coordinator) cleanupOrphanedAssistantMessages(ctx context.Context, sessionID string, originalErr error) {
	msgs, listErr := c.messages.List(ctx, sessionID)
	if listErr != nil {
		slog.Warn("Failed to list messages for cleanup",
			"session", sessionID, "error", listErr)
		return
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == message.Assistant && !msgs[i].IsFinished() {
			msgs[i].FinishThinking()
			msgs[i].AddFinish(message.FinishReasonError, "Agent tool failed", originalErr.Error())
			if updateErr := c.messages.Update(ctx, msgs[i]); updateErr != nil {
				slog.Warn("Failed to update orphaned assistant message",
					"session", sessionID, "message_id", msgs[i].ID, "error", updateErr)
			} else {
				slog.Info("Cleaned up orphaned assistant message",
					"session", sessionID, "message_id", msgs[i].ID)
			}
			break
		}
	}
}
