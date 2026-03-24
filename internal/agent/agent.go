// Package agent is the core orchestration layer for Crush AI agents.
//
// It provides session-based AI agent functionality for managing
// conversations, tool execution, and message handling. It coordinates
// interactions between language models, messages, sessions, and tools while
// handling features like automatic summarization, queuing, and token
// management.
package agent

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/bedrock"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	"charm.land/fantasy/providers/openrouter"
	"charm.land/fantasy/providers/vercel"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/agent/hyper"
	"github.com/charmbracelet/crush/internal/agent/tools"
	"github.com/charmbracelet/crush/internal/agent/tools/mcp"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/csync"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/stringext"
	"github.com/charmbracelet/x/exp/charmtone"
)

const (
	defaultSessionName = "Untitled Session"

	// reserveTokensForResponse is kept when estimating if history fits the context window.
	reserveTokensForResponse = 8192

	// Constants for auto-summarization thresholds
	largeContextWindowThreshold = 200_000
	largeContextWindowBuffer    = 20_000
	smallContextWindowRatio     = 0.2
	subAgentContextWindowRatio  = 0.4
)

//go:embed templates/title.md
var titlePrompt []byte

//go:embed templates/summary.md
var summaryPrompt []byte

// Used to remove <think> tags from generated titles.
var thinkTagRegex = regexp.MustCompile(`<think>.*?</think>`)

type SessionAgentCall struct {
	SessionID        string
	Prompt           string
	ProviderOptions  fantasy.ProviderOptions
	Attachments      []message.Attachment
	MaxOutputTokens  int64
	Temperature      *float64
	TopP             *float64
	TopK             *int64
	FrequencyPenalty *float64
	PresencePenalty  *float64

	// Workflow mode: follow user instructions to completion with optional continuation.
	WorkflowMode              bool
	WorkflowContinuationCount int
	WorkflowEndTurnCount      int

	// Engine mode fields: set by the workflow engine to customize phase execution.
	SystemPromptOverride string
	EndTurnMaxCont       int
	AllowedTools         []string
}

type SessionAgent interface {
	Run(context.Context, SessionAgentCall) (*fantasy.AgentResult, error)
	SetModels(large Model, small Model)
	SetTools(tools []fantasy.AgentTool)
	SetSystemPrompt(systemPrompt string)
	Cancel(sessionID string)
	CancelAll()
	IsSessionBusy(sessionID string) bool
	IsBusy() bool
	QueuedPrompts(sessionID string) int
	QueuedPromptsList(sessionID string) []string
	ClearQueue(sessionID string)
	Summarize(context.Context, string, fantasy.ProviderOptions) error
	Model() Model
}

type Model struct {
	Model      fantasy.LanguageModel
	CatwalkCfg catwalk.Model
	ModelCfg   config.SelectedModel
}

type sessionAgent struct {
	largeModel         *csync.Value[Model]
	smallModel         *csync.Value[Model]
	systemPromptPrefix *csync.Value[string]
	systemPrompt       *csync.Value[string]
	tools              *csync.Slice[fantasy.AgentTool]

	isSubAgent           bool
	sessions             session.Service
	messages             message.Service
	disableAutoSummarize bool
	isYolo               bool
	cfg                  *config.Config

	messageQueue   *csync.Map[string, []SessionAgentCall]
	activeRequests *csync.Map[string, context.CancelFunc]
}

type SessionAgentOptions struct {
	LargeModel           Model
	SmallModel           Model
	SystemPromptPrefix   string
	SystemPrompt         string
	IsSubAgent           bool
	DisableAutoSummarize bool
	IsYolo               bool
	Sessions             session.Service
	Messages             message.Service
	Tools                []fantasy.AgentTool
	Config               *config.Config
}

func NewSessionAgent(
	opts SessionAgentOptions,
) SessionAgent {
	return &sessionAgent{
		largeModel:           csync.NewValue(opts.LargeModel),
		smallModel:           csync.NewValue(opts.SmallModel),
		systemPromptPrefix:   csync.NewValue(opts.SystemPromptPrefix),
		systemPrompt:         csync.NewValue(opts.SystemPrompt),
		isSubAgent:           opts.IsSubAgent,
		sessions:             opts.Sessions,
		messages:             opts.Messages,
		disableAutoSummarize: opts.DisableAutoSummarize,
		tools:                csync.NewSliceFrom(opts.Tools),
		isYolo:               opts.IsYolo,
		cfg:                  opts.Config,
		messageQueue:         csync.NewMap[string, []SessionAgentCall](),
		activeRequests:       csync.NewMap[string, context.CancelFunc](),
	}
}

func (a *sessionAgent) Run(ctx context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
	if call.Prompt == "" && !message.ContainsTextAttachment(call.Attachments) {
		return nil, ErrEmptyPrompt
	}
	if call.SessionID == "" {
		return nil, ErrSessionMissing
	}

	// Queue the message if busy.
	if a.IsSessionBusy(call.SessionID) {
		existing, ok := a.messageQueue.Get(call.SessionID)
		if !ok {
			existing = []SessionAgentCall{}
		}
		existing = append(existing, call)
		a.messageQueue.Set(call.SessionID, existing)
		return nil, nil
	}

	for {
		result, err := a.runOnce(ctx, call)
		if err != nil {
			slog.Warn("Run loop exiting with error",
				"session", call.SessionID,
				"workflow_mode", call.WorkflowMode,
				"error", err)
			return result, err
		}
		queuedMessages, ok := a.messageQueue.Get(call.SessionID)
		if !ok || len(queuedMessages) == 0 {
			slog.Info("Run loop finished, no more queued messages",
				"session", call.SessionID,
				"workflow_mode", call.WorkflowMode)
			return result, nil
		}
		slog.Info("Processing queued message",
			"session", call.SessionID,
			"remaining", len(queuedMessages)-1)
		call = queuedMessages[0]
		a.messageQueue.Set(call.SessionID, queuedMessages[1:])
	}
}

func (a *sessionAgent) runOnce(ctx context.Context, call SessionAgentCall) (*fantasy.AgentResult, error) {
	slog.Info("RunOnce started",
		"session", call.SessionID,
		"workflow_mode", call.WorkflowMode,
		"continuation", call.WorkflowContinuationCount,
		"is_sub_agent", a.isSubAgent)

	// Copy mutable fields under lock to avoid races with SetTools/SetModels.
	agentTools := a.tools.Copy()
	largeModel := a.largeModel.Get()

	systemPrompt := a.systemPrompt.Get()
	if call.SystemPromptOverride != "" {
		systemPrompt = call.SystemPromptOverride
	}

	// Filter tools when the engine specifies an allow-list.
	if len(call.AllowedTools) > 0 {
		allowed := make(map[string]bool, len(call.AllowedTools))
		for _, name := range call.AllowedTools {
			allowed[name] = true
		}
		filtered := make([]fantasy.AgentTool, 0, len(agentTools))
		for _, t := range agentTools {
			if allowed[t.Info().Name] {
				filtered = append(filtered, t)
			}
		}
		agentTools = filtered
	}

	promptPrefix := a.systemPromptPrefix.Get()
	var instructions strings.Builder

	for _, server := range mcp.GetStates() {
		if server.State != mcp.StateConnected {
			continue
		}
		if s := server.Client.InitializeResult().Instructions; s != "" {
			instructions.WriteString(s)
			instructions.WriteString("\n\n")
		}
	}

	if s := instructions.String(); s != "" {
		systemPrompt += "\n\n<mcp-instructions>\n" + s + "\n</mcp-instructions>"
	}

	if len(agentTools) > 0 {
		// Add Anthropic caching to the last tool.
		agentTools[len(agentTools)-1].SetProviderOptions(a.getCacheControlOptions())
	}

	agent := fantasy.NewAgent(
		largeModel.Model,
		fantasy.WithSystemPrompt(systemPrompt),
		fantasy.WithTools(agentTools...),
	)

	sessionLock := sync.Mutex{}
	currentSession, err := a.sessions.Get(ctx, call.SessionID)
	if err != nil {
		return nil, fmt.Errorf("failed to get session: %w", err)
	}

	msgs, err := a.getSessionMessages(ctx, currentSession)
	if err != nil {
		return nil, fmt.Errorf("failed to get session messages: %w", err)
	}

	var wg sync.WaitGroup
	// Generate title if first message.
	if len(msgs) == 0 {
		titleCtx, titleCancel := context.WithTimeout(ctx, 2*time.Minute)
		wg.Go(func() {
			defer titleCancel()
			a.generateTitle(titleCtx, call.SessionID, call.Prompt)
		})
	}
	defer wg.Wait()

	history, files := a.preparePrompt(msgs, call.Attachments...)
	promptForEstimate := message.PromptWithTextAttachments(call.Prompt, call.Attachments)
	var filesSize int
	for _, f := range files {
		filesSize += len(f.Data)
	}
	safeLimit := int64(largeModel.CatwalkCfg.ContextWindow) - reserveTokensForResponse
	if len(msgs) > 0 {
		estimated := estimateHistoryTokens(history, promptForEstimate, systemPrompt, filesSize)
		if estimated > safeLimit {
			if summarizeErr := a.summarize(ctx, call.SessionID, call.ProviderOptions, true); summarizeErr != nil {
				return nil, summarizeErr
			}
			currentSession, err = a.sessions.Get(ctx, call.SessionID)
			if err != nil {
				return nil, fmt.Errorf("failed to get session after summarize: %w", err)
			}
			msgs, err = a.getSessionMessages(ctx, currentSession)
			if err != nil {
				return nil, fmt.Errorf("failed to get session messages after summarize: %w", err)
			}
			_, err = a.createUserMessage(ctx, call)
			if err != nil {
				return nil, err
			}
			msgs, err = a.getSessionMessages(ctx, currentSession)
			if err != nil {
				return nil, fmt.Errorf("failed to get session messages: %w", err)
			}
			history, files = a.preparePrompt(msgs, call.Attachments...)
		} else {
			_, err = a.createUserMessage(ctx, call)
			if err != nil {
				return nil, err
			}
		}
	} else {
		_, err = a.createUserMessage(ctx, call)
		if err != nil {
			return nil, err
		}
	}

	// Add the session to the context.
	ctx = context.WithValue(ctx, tools.SessionIDContextKey, call.SessionID)

	genCtx, cancel := context.WithCancel(ctx)
	a.activeRequests.Set(call.SessionID, cancel)

	defer cancel()
	defer a.activeRequests.Del(call.SessionID)

	startTime := time.Now()
	a.eventPromptSent(call.SessionID)

	retryCount := 16
	if a.cfg != nil {
		retryCount = a.cfg.GetLLMRetryCount()
	}

	var currentAssistant *message.Message
	var shouldSummarize bool
	var result *fantasy.AgentResult
	for attempt := 0; attempt <= retryCount; attempt++ {
		// No overall stream timeout: the full model+tool loop runs until completion
		// or user cancel. Per-LLM-call timeout would require fantasy support.
		result, err = agent.Stream(genCtx, fantasy.AgentStreamCall{
			Prompt:           message.PromptWithTextAttachments(call.Prompt, call.Attachments),
			Files:            files,
			Messages:         history,
			ProviderOptions:  call.ProviderOptions,
			MaxOutputTokens:  &call.MaxOutputTokens,
			TopP:             call.TopP,
			Temperature:      call.Temperature,
			PresencePenalty:  call.PresencePenalty,
			TopK:             call.TopK,
			FrequencyPenalty: call.FrequencyPenalty,
			PrepareStep: func(callContext context.Context, options fantasy.PrepareStepFunctionOptions) (_ context.Context, prepared fantasy.PrepareStepResult, err error) {
				prepared.Messages = options.Messages
				for i := range prepared.Messages {
					prepared.Messages[i].ProviderOptions = nil
				}

				queuedCalls, _ := a.messageQueue.Get(call.SessionID)
				a.messageQueue.Del(call.SessionID)
				for _, queued := range queuedCalls {
					userMessage, createErr := a.createUserMessage(callContext, queued)
					if createErr != nil {
						return callContext, prepared, createErr
					}
					prepared.Messages = append(prepared.Messages, userMessage.ToAIMessage()...)
				}

				prepared.Messages = a.workaroundProviderMediaLimitations(prepared.Messages, largeModel)

				lastSystemRoleInx := 0
				systemMessageUpdated := false
				for i, msg := range prepared.Messages {
					// Only add cache control to the last message.
					if msg.Role == fantasy.MessageRoleSystem {
						lastSystemRoleInx = i
					} else if !systemMessageUpdated {
						prepared.Messages[lastSystemRoleInx].ProviderOptions = a.getCacheControlOptions()
						systemMessageUpdated = true
					}
					// Than add cache control to the last 2 messages.
					if i > len(prepared.Messages)-3 {
						prepared.Messages[i].ProviderOptions = a.getCacheControlOptions()
					}
				}

				if promptPrefix != "" {
					prepared.Messages = append([]fantasy.Message{fantasy.NewSystemMessage(promptPrefix)}, prepared.Messages...)
				}

				var assistantMsg message.Message
				assistantMsg, err = a.messages.Create(callContext, call.SessionID, message.CreateMessageParams{
					Role:     message.Assistant,
					Parts:    []message.ContentPart{},
					Model:    largeModel.ModelCfg.Model,
					Provider: largeModel.ModelCfg.Provider,
				})
				if err != nil {
					return callContext, prepared, err
				}
				callContext = context.WithValue(callContext, tools.MessageIDContextKey, assistantMsg.ID)
				callContext = context.WithValue(callContext, tools.SupportsImagesContextKey, largeModel.CatwalkCfg.SupportsImages)
				callContext = context.WithValue(callContext, tools.ModelNameContextKey, largeModel.CatwalkCfg.Name)
				currentAssistant = &assistantMsg
				return callContext, prepared, err
			},
			OnReasoningStart: func(id string, reasoning fantasy.ReasoningContent) error {
				currentAssistant.AppendReasoningContent(reasoning.Text)
				return a.messages.Update(genCtx, *currentAssistant)
			},
			OnReasoningDelta: func(id string, text string) error {
				currentAssistant.AppendReasoningContent(text)
				return a.messages.Update(genCtx, *currentAssistant)
			},
			OnReasoningEnd: func(id string, reasoning fantasy.ReasoningContent) error {
				// handle anthropic signature
				if anthropicData, ok := reasoning.ProviderMetadata[anthropic.Name]; ok {
					if reasoning, ok := anthropicData.(*anthropic.ReasoningOptionMetadata); ok {
						currentAssistant.AppendReasoningSignature(reasoning.Signature)
					}
				}
				if googleData, ok := reasoning.ProviderMetadata[google.Name]; ok {
					if reasoning, ok := googleData.(*google.ReasoningMetadata); ok {
						currentAssistant.AppendThoughtSignature(reasoning.Signature, reasoning.ToolID)
					}
				}
				if openaiData, ok := reasoning.ProviderMetadata[openai.Name]; ok {
					if reasoning, ok := openaiData.(*openai.ResponsesReasoningMetadata); ok {
						currentAssistant.SetReasoningResponsesData(reasoning)
					}
				}
				currentAssistant.FinishThinking()
				return a.messages.Update(genCtx, *currentAssistant)
			},
			OnTextDelta: func(id string, text string) error {
				// Strip leading newline from initial text content. This is is
				// particularly important in non-interactive mode where leading
				// newlines are very visible.
				if len(currentAssistant.Parts) == 0 {
					text = strings.TrimPrefix(text, "\n")
				}

				currentAssistant.AppendContent(text)
				return a.messages.Update(genCtx, *currentAssistant)
			},
			OnToolInputStart: func(id string, toolName string) error {
				toolCall := message.ToolCall{
					ID:               id,
					Name:             toolName,
					ProviderExecuted: false,
					Finished:         false,
				}
				currentAssistant.AddToolCall(toolCall)
				return a.messages.Update(genCtx, *currentAssistant)
			},
			OnRetry: func(err *fantasy.ProviderError, delay time.Duration) {
				// TODO: implement
			},
			OnToolCall: func(tc fantasy.ToolCallContent) error {
				toolCall := message.ToolCall{
					ID:               tc.ToolCallID,
					Name:             tc.ToolName,
					Input:            tc.Input,
					ProviderExecuted: false,
					Finished:         true,
				}
				currentAssistant.AddToolCall(toolCall)
				return a.messages.Update(genCtx, *currentAssistant)
			},
			OnToolResult: func(result fantasy.ToolResultContent) error {
				toolResult := a.convertToToolResult(result)
				_, createMsgErr := a.messages.Create(genCtx, currentAssistant.SessionID, message.CreateMessageParams{
					Role: message.Tool,
					Parts: []message.ContentPart{
						toolResult,
					},
				})
				return createMsgErr
			},
			OnStepFinish: func(stepResult fantasy.StepResult) error {
				finishReason := message.FinishReasonUnknown
				switch stepResult.FinishReason {
				case fantasy.FinishReasonLength:
					finishReason = message.FinishReasonMaxTokens
				case fantasy.FinishReasonStop:
					finishReason = message.FinishReasonEndTurn
				case fantasy.FinishReasonToolCalls:
					finishReason = message.FinishReasonToolUse
				}
				currentAssistant.AddFinish(finishReason, "", "")
				sessionLock.Lock()
				defer sessionLock.Unlock()

				updatedSession, getSessionErr := a.sessions.Get(ctx, call.SessionID)
				if getSessionErr != nil {
					return getSessionErr
				}
				a.updateSessionUsage(largeModel, &updatedSession, stepResult.Usage, a.openrouterCost(stepResult.ProviderMetadata))
				_, sessionErr := a.sessions.Save(ctx, updatedSession)
				if sessionErr != nil {
					return sessionErr
				}
				currentSession = updatedSession
				return a.messages.Update(genCtx, *currentAssistant)
			},
			StopWhen: []fantasy.StopCondition{
				func(steps []fantasy.StepResult) bool {
					// If the last step was truncated by max_tokens, the LLM
					// may have been mid-edit/write. Give it one more step to
					// complete the interrupted output before enforcing the
					// context window limit. Without this, large Edit/Write
					// tool calls get truncated and left in "in progress"
					// state with no chance to recover.
					if len(steps) > 0 && steps[len(steps)-1].FinishReason == fantasy.FinishReasonLength {
						slog.Info("Skipping context window check: last step was truncated by max_tokens, allowing continuation",
							"session", call.SessionID,
							"total_steps", len(steps))
						return false
					}

					cw := int64(largeModel.CatwalkCfg.ContextWindow)
					tokens := currentSession.CompletionTokens + currentSession.PromptTokens
					remaining := cw - tokens
					var threshold int64
					if a.isSubAgent {
						threshold = int64(float64(cw) * subAgentContextWindowRatio)
					} else if cw > largeContextWindowThreshold {
						threshold = largeContextWindowBuffer
					} else {
						threshold = int64(float64(cw) * smallContextWindowRatio)
					}
					if (remaining <= threshold) && !a.disableAutoSummarize {
						slog.Info("Context window limit reached, triggering auto-summarize",
							"session", call.SessionID,
							"context_window", cw,
							"tokens_used", tokens,
							"remaining", remaining,
							"threshold", threshold)
						shouldSummarize = true
						return true
					}
					return false
				},
				func(steps []fantasy.StepResult) bool {
					loopDetected := hasRepeatedToolCalls(steps, loopDetectionWindowSize, loopDetectionMaxRepeats)
					if loopDetected {
						slog.Warn("Loop detection triggered, stopping stream",
							"session", call.SessionID,
							"window_size", loopDetectionWindowSize,
							"max_repeats", loopDetectionMaxRepeats,
							"total_steps", len(steps))
					}
					return loopDetected
				},
			},
		})
		if err == nil {
			break
		}
		if errors.Is(err, context.Canceled) {
			break
		}
		if isContextOverflowError(err) && !a.disableAutoSummarize {
			slog.Warn("Context overflow detected, summarizing and retrying",
				"session", call.SessionID,
				"attempt", attempt+1,
			)
			if sumErr := a.summarize(ctx, call.SessionID, call.ProviderOptions, true); sumErr == nil {
				currentSession, _ = a.sessions.Get(ctx, call.SessionID)
				msgs, _ = a.getSessionMessages(ctx, currentSession)
				history, files = a.preparePrompt(msgs, call.Attachments...)
				if currentAssistant != nil {
					_ = a.messages.Delete(ctx, currentAssistant.ID)
					currentAssistant = nil
				}
				continue
			}
		}
		if currentAssistant != nil && attempt < retryCount && isRetryableStreamError(err) {
			var pErr *fantasy.ProviderError
			retryReason := "unknown"
			if errors.As(err, &pErr) {
				retryReason = fmt.Sprintf("provider_%d", pErr.StatusCode)
			} else if errors.Is(err, io.ErrUnexpectedEOF) {
				retryReason = "unexpected_eof"
			}
			slog.Warn("LLM stream failed, retrying",
				"attempt", attempt+1,
				"max_attempts", retryCount+1,
				"retry_reason", retryReason,
				"error", err,
			)
			_ = a.messages.Delete(ctx, currentAssistant.ID)
			currentAssistant = nil
			backoff := time.Duration(1<<uint(attempt)) * time.Second
			const maxBackoff = 2 * time.Minute
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			doContinue := true
			select {
			case <-time.After(backoff):
			case <-genCtx.Done():
				err = genCtx.Err()
				doContinue = false
			}
			if !doContinue {
				break
			}
			continue
		}
		break
	}

	a.eventPromptResponded(call.SessionID, time.Since(startTime).Truncate(time.Second))

	if err != nil {
		var provErr *fantasy.ProviderError
		errType := "unknown"
		if errors.As(err, &provErr) {
			errType = fmt.Sprintf("provider_%d", provErr.StatusCode)
		} else if errors.Is(err, context.Canceled) {
			errType = "canceled"
		} else if errors.Is(err, context.DeadlineExceeded) {
			errType = "deadline_exceeded"
		}
		slog.Warn("Stream completed with error",
			"session", call.SessionID,
			"error_type", errType,
			"error", err)

		isCancelErr := errors.Is(err, context.Canceled)
		isPermissionErr := errors.Is(err, permission.ErrorPermissionDenied)
		if currentAssistant == nil {
			return result, err
		}
		// Ensure we finish thinking on error to close the reasoning state.
		currentAssistant.FinishThinking()
		toolCalls := currentAssistant.ToolCalls()
		// INFO: we use the parent context here because the genCtx has been cancelled.
		msgs, createErr := a.messages.List(ctx, currentAssistant.SessionID)
		if createErr != nil {
			return nil, createErr
		}
		for _, tc := range toolCalls {
			if !tc.Finished {
				tc.Finished = true
				tc.Input = "{}"
				currentAssistant.AddToolCall(tc)
				updateErr := a.messages.Update(ctx, *currentAssistant)
				if updateErr != nil {
					return nil, updateErr
				}
			}

			found := false
			for _, msg := range msgs {
				if msg.Role == message.Tool {
					for _, tr := range msg.ToolResults() {
						if tr.ToolCallID == tc.ID {
							found = true
							break
						}
					}
				}
				if found {
					break
				}
			}
			if found {
				continue
			}
			content := "There was an error while executing the tool"
			if isCancelErr {
				content = "Tool execution canceled by user"
			} else if isPermissionErr {
				content = "User denied permission"
			}
			toolResult := message.ToolResult{
				ToolCallID: tc.ID,
				Name:       tc.Name,
				Content:    content,
				IsError:    true,
			}
			_, createErr = a.messages.Create(ctx, currentAssistant.SessionID, message.CreateMessageParams{
				Role: message.Tool,
				Parts: []message.ContentPart{
					toolResult,
				},
			})
			if createErr != nil {
				return nil, createErr
			}
		}
		var fantasyErr *fantasy.Error
		var providerErr *fantasy.ProviderError
		const defaultTitle = "Provider Error"
		linkStyle := lipgloss.NewStyle().Foreground(charmtone.Guac).Underline(true)
		if isCancelErr {
			currentAssistant.AddFinish(message.FinishReasonCanceled, "User canceled request", "")
		} else if isPermissionErr {
			currentAssistant.AddFinish(message.FinishReasonPermissionDenied, "User denied permission", "")
		} else if errors.Is(err, hyper.ErrNoCredits) {
			url := hyper.BaseURL()
			link := linkStyle.Hyperlink(url, "id=hyper").Render(url)
			currentAssistant.AddFinish(message.FinishReasonError, "No credits", "You're out of credits. Add more at "+link)
		} else if errors.As(err, &providerErr) {
			if providerErr.Message == "The requested model is not supported." {
				url := "https://github.com/settings/copilot/features"
				link := linkStyle.Hyperlink(url, "id=copilot").Render(url)
				currentAssistant.AddFinish(
					message.FinishReasonError,
					"Copilot model not enabled",
					fmt.Sprintf("%q is not enabled in Copilot. Go to the following page to enable it. Then, wait 5 minutes before trying again. %s", largeModel.CatwalkCfg.Name, link),
				)
			} else {
				currentAssistant.AddFinish(message.FinishReasonError, cmp.Or(stringext.Capitalize(providerErr.Title), defaultTitle), providerErr.Message)
			}
		} else if errors.As(err, &fantasyErr) {
			currentAssistant.AddFinish(message.FinishReasonError, cmp.Or(stringext.Capitalize(fantasyErr.Title), defaultTitle), fantasyErr.Message)
		} else {
			currentAssistant.AddFinish(message.FinishReasonError, defaultTitle, err.Error())
		}
		// Note: we use the parent context here because the genCtx has been
		// cancelled.
		updateErr := a.messages.Update(ctx, *currentAssistant)
		if updateErr != nil {
			return nil, updateErr
		}

		// In workflow mode, transient errors (provider 429/5xx, network
		// failures, etc.) should not permanently kill the workflow. Queue
		// a continuation so the model can recover and resume the task.
		// We only skip continuation for deliberate stops: user cancel,
		// permission denied, and no-credits (which need user action).
		if call.WorkflowMode && !isCancelErr && !isPermissionErr && !errors.Is(err, hyper.ErrNoCredits) {
			maxCont := 3
			if a.cfg != nil {
				maxCont = a.cfg.GetWorkflowMaxContinuations()
			}
			if call.WorkflowContinuationCount < maxCont {
				continuationCall := call
				continuationCall.Prompt = fmt.Sprintf(
					"The previous response encountered an error (%s). Please continue the task from where you left off. Do not repeat completed work.",
					errType,
				)
				continuationCall.WorkflowContinuationCount = call.WorkflowContinuationCount + 1
				existing, _ := a.messageQueue.Get(call.SessionID)
				if existing == nil {
					existing = []SessionAgentCall{}
				}
				existing = append(existing, continuationCall)
				a.messageQueue.Set(call.SessionID, existing)
				slog.Info("Workflow continuation queued after error",
					"session", call.SessionID,
					"count", continuationCall.WorkflowContinuationCount,
					"max", maxCont,
					"error_type", errType)
				// Return nil error so Run() processes the queued
				// continuation instead of propagating the failure.
				return result, nil
			}
			slog.Warn("Workflow continuation limit reached on error path",
				"session", call.SessionID,
				"count", call.WorkflowContinuationCount,
				"max", maxCont,
				"error_type", errType)
		}
		return nil, err
	}

	// Clean up any tool calls left in "in progress" state. This happens
	// when the LLM hit max_tokens while generating tool call input
	// (e.g. a large Edit/Write), truncating the response. The tool call
	// was started (OnToolInputStart) but never completed
	// (OnToolInputDone), so it shows as "still executing" in the UI.
	// We finalize them here and create placeholder tool results so the
	// conversation history stays consistent.
	if currentAssistant != nil {
		toolCalls := currentAssistant.ToolCalls()
		msgs, _ := a.messages.List(ctx, currentAssistant.SessionID)
		needsUpdate := false
		for _, tc := range toolCalls {
			if tc.Finished {
				continue
			}
			slog.Warn("Finalizing unfinished tool call after stream completion",
				"session", call.SessionID,
				"tool_call_id", tc.ID,
				"tool_name", tc.Name,
				"finish_reason", currentAssistant.FinishReason())
			tc.Finished = true
			tc.Input = "{}"
			currentAssistant.AddToolCall(tc)
			needsUpdate = true

			// Check whether a tool result already exists for this call.
			found := false
			for _, msg := range msgs {
				if msg.Role == message.Tool {
					for _, tr := range msg.ToolResults() {
						if tr.ToolCallID == tc.ID {
							found = true
							break
						}
					}
				}
				if found {
					break
				}
			}
			if !found {
				_, _ = a.messages.Create(ctx, currentAssistant.SessionID, message.CreateMessageParams{
					Role: message.Tool,
					Parts: []message.ContentPart{
						message.ToolResult{
							ToolCallID: tc.ID,
							Name:       tc.Name,
							Content:    "Tool call was interrupted because the model output was truncated (max_tokens limit). The operation may not have completed.",
							IsError:    true,
						},
					},
				})
			}
		}
		if needsUpdate {
			_ = a.messages.Update(ctx, *currentAssistant)
		}
	}

	// Workflow mode: optionally re-queue a continuation so the model
	// continues until done. We continue on:
	//   - EndTurn: model chose to stop, but task may not be complete.
	//   - Unknown: transient network/provider error.
	//   - MaxTokens: output was truncated by token limit.
	//   - ToolUse: a StopCondition (context window or loop detection)
	//     fired while the model was still making tool calls. Without
	//     this the workflow would silently stop mid-task.
	if call.WorkflowMode && currentAssistant != nil {
		fr := currentAssistant.FinishReason()
		shouldContinue := fr == message.FinishReasonEndTurn ||
			fr == message.FinishReasonUnknown ||
			fr == message.FinishReasonMaxTokens ||
			fr == message.FinishReasonToolUse

		slog.Info("Workflow continuation check",
			"session", call.SessionID,
			"finish_reason", fr,
			"should_continue", shouldContinue,
			"continuation_count", call.WorkflowContinuationCount,
			"end_turn_count", call.WorkflowEndTurnCount)

		// If the stream ended with an unknown reason (e.g. network_error)
		// and produced no useful content, remove the empty assistant
		// message so it doesn't pollute the conversation history.
		if fr == message.FinishReasonUnknown &&
			currentAssistant.Content().Text == "" &&
			len(currentAssistant.ToolCalls()) == 0 {
			slog.Warn("Stream finished with unknown reason, cleaning up empty response",
				"session", call.SessionID)
			_ = a.messages.Delete(ctx, currentAssistant.ID)
		}

		if shouldContinue {
			maxCont := 3
			if a.cfg != nil {
				maxCont = a.cfg.GetWorkflowMaxContinuations()
			}

			// EndTurn has a default cap of 3 continuations: the model
			// believes the task is done, so we only nudge it a few
			// times to double-check before accepting the decision.
			// The engine can override this via SessionAgentCall.EndTurnMaxCont.
			endTurnMax := 3
			if call.EndTurnMaxCont > 0 {
				endTurnMax = call.EndTurnMaxCont
			}
			isEndTurn := fr == message.FinishReasonEndTurn
			canContinue := false
			if isEndTurn {
				canContinue = call.WorkflowEndTurnCount < endTurnMax
			} else {
				canContinue = call.WorkflowContinuationCount < maxCont
			}

			if canContinue {
				continuationCall := call
				switch fr {
				case message.FinishReasonEndTurn:
					continuationCall.Prompt = "Review the original task carefully. If ANY steps were skipped, summarized, or deferred (including steps described as skipped \"for brevity\" or \"due to time\"), go back and complete them now. If every step is truly done, confirm completion. Do not repeat already-completed work."
					continuationCall.WorkflowEndTurnCount = call.WorkflowEndTurnCount + 1
				case message.FinishReasonUnknown:
					continuationCall.Prompt = "The previous response was interrupted due to a transient error. Please continue the task from where you left off. Do not repeat completed work."
				case message.FinishReasonToolUse:
					// StopCondition fired mid-tool-use (e.g. loop detection
					// or context window). Tell the model what happened so it
					// can adjust its approach.
					continuationCall.Prompt = "The previous response was interrupted because a safety limit was reached (possible loop detection or context window limit). Please continue the task from where you left off. If you were polling a background job, consider waiting longer between checks. Do not repeat completed work."
				default:
					continuationCall.Prompt = "Your output was truncated. Continue the task from where you left off. Do not repeat completed work."
				}
				continuationCall.WorkflowContinuationCount = call.WorkflowContinuationCount + 1
				existing, _ := a.messageQueue.Get(call.SessionID)
				if existing == nil {
					existing = []SessionAgentCall{}
				}
				existing = append(existing, continuationCall)
				a.messageQueue.Set(call.SessionID, existing)
				effectiveMax := maxCont
				if isEndTurn {
					effectiveMax = endTurnMax
				}
				slog.Info("Workflow continuation queued",
					"session", call.SessionID,
					"count", continuationCall.WorkflowContinuationCount,
					"end_turn_count", continuationCall.WorkflowEndTurnCount,
					"max", effectiveMax,
					"reason", fr)
			} else {
				slog.Warn("Workflow continuation limit reached",
					"session", call.SessionID,
					"count", call.WorkflowContinuationCount,
					"end_turn_count", call.WorkflowEndTurnCount,
					"max", maxCont,
					"finish_reason", fr)
			}
		}
	}

	if shouldSummarize {
		slog.Info("Auto-summarize triggered", "session", call.SessionID)
		if summarizeErr := a.summarize(genCtx, call.SessionID, call.ProviderOptions, true); summarizeErr != nil {
			slog.Warn("Auto-summarize failed, continuing without summary",
				"session", call.SessionID, "error", summarizeErr)
		}
		// If the agent wasn't done, re-queue with context about the interruption.
		if len(currentAssistant.ToolCalls()) > 0 {
			existing, ok := a.messageQueue.Get(call.SessionID)
			if !ok {
				existing = []SessionAgentCall{}
			}
			call.Prompt = fmt.Sprintf("The previous session was interrupted because it got too long, the initial user request was: `%s`", call.Prompt)
			existing = append(existing, call)
			a.messageQueue.Set(call.SessionID, existing)
		}
	}

	slog.Info("Run completed", "session", call.SessionID)
	return result, nil
}

func (a *sessionAgent) Summarize(ctx context.Context, sessionID string, opts fantasy.ProviderOptions) error {
	return a.summarize(ctx, sessionID, opts, false)
}

// summarize performs conversation summarization. When internal is true, the
// IsSessionBusy check is skipped so that callers inside Run (which already
// hold the activeRequests entry) can summarize without deadlocking.
func (a *sessionAgent) summarize(ctx context.Context, sessionID string, opts fantasy.ProviderOptions, internal bool) error {
	if !internal && a.IsSessionBusy(sessionID) {
		return ErrSessionBusy
	}

	slog.Info("Summarize started", "session", sessionID)

	// Copy mutable fields under lock to avoid races with SetModels.
	largeModel := a.largeModel.Get()
	systemPromptPrefix := a.systemPromptPrefix.Get()

	currentSession, err := a.sessions.Get(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("failed to get session: %w", err)
	}
	msgs, err := a.getSessionMessages(ctx, currentSession)
	if err != nil {
		return err
	}
	if len(msgs) == 0 {
		// Nothing to summarize.
		return nil
	}

	aiMsgs, _ := a.preparePrompt(msgs)

	// Use a separate key so we don't overwrite Run's activeRequests entry.
	sumKey := sessionID + "-summarize"
	genCtx, cancel := context.WithCancel(ctx)
	a.activeRequests.Set(sumKey, cancel)
	defer a.activeRequests.Del(sumKey)
	defer cancel()

	agent := fantasy.NewAgent(largeModel.Model,
		fantasy.WithSystemPrompt(string(summaryPrompt)),
	)
	summaryMessage, err := a.messages.Create(ctx, sessionID, message.CreateMessageParams{
		Role:             message.Assistant,
		Model:            largeModel.Model.Model(),
		Provider:         largeModel.Model.Provider(),
		IsSummaryMessage: true,
	})
	if err != nil {
		return err
	}

	summaryPromptText := buildSummaryPrompt(currentSession.Todos)

	resp, err := agent.Stream(genCtx, fantasy.AgentStreamCall{
		Prompt:          summaryPromptText,
		Messages:        aiMsgs,
		ProviderOptions: opts,
		PrepareStep: func(callContext context.Context, options fantasy.PrepareStepFunctionOptions) (_ context.Context, prepared fantasy.PrepareStepResult, err error) {
			prepared.Messages = options.Messages
			if systemPromptPrefix != "" {
				prepared.Messages = append([]fantasy.Message{fantasy.NewSystemMessage(systemPromptPrefix)}, prepared.Messages...)
			}
			return callContext, prepared, nil
		},
		OnReasoningDelta: func(id string, text string) error {
			summaryMessage.AppendReasoningContent(text)
			return a.messages.Update(genCtx, summaryMessage)
		},
		OnReasoningEnd: func(id string, reasoning fantasy.ReasoningContent) error {
			// Handle anthropic signature.
			if anthropicData, ok := reasoning.ProviderMetadata["anthropic"]; ok {
				if signature, ok := anthropicData.(*anthropic.ReasoningOptionMetadata); ok && signature.Signature != "" {
					summaryMessage.AppendReasoningSignature(signature.Signature)
				}
			}
			summaryMessage.FinishThinking()
			return a.messages.Update(genCtx, summaryMessage)
		},
		OnTextDelta: func(id, text string) error {
			summaryMessage.AppendContent(text)
			return a.messages.Update(genCtx, summaryMessage)
		},
	})
	if err != nil {
		isCancelErr := errors.Is(err, context.Canceled)
		if isCancelErr {
			// User cancelled summarize; remove the summary message.
			deleteErr := a.messages.Delete(ctx, summaryMessage.ID)
			return deleteErr
		}
		return err
	}

	summaryMessage.AddFinish(message.FinishReasonEndTurn, "", "")
	err = a.messages.Update(genCtx, summaryMessage)
	if err != nil {
		return err
	}

	var openrouterCost *float64
	for _, step := range resp.Steps {
		stepCost := a.openrouterCost(step.ProviderMetadata)
		if stepCost != nil {
			newCost := *stepCost
			if openrouterCost != nil {
				newCost += *openrouterCost
			}
			openrouterCost = &newCost
		}
	}

	a.updateSessionUsage(largeModel, &currentSession, resp.TotalUsage, openrouterCost)

	// Just in case, get just the last usage info.
	usage := resp.Response.Usage
	currentSession.SummaryMessageID = summaryMessage.ID
	currentSession.CompletionTokens = usage.OutputTokens
	currentSession.PromptTokens = 0
	_, err = a.sessions.Save(genCtx, currentSession)

	slog.Info("Summarize completed", "session", sessionID)
	return err
}

func (a *sessionAgent) getCacheControlOptions() fantasy.ProviderOptions {
	if t, _ := strconv.ParseBool(os.Getenv("CRUSH_DISABLE_ANTHROPIC_CACHE")); t {
		return fantasy.ProviderOptions{}
	}
	return fantasy.ProviderOptions{
		anthropic.Name: &anthropic.ProviderCacheControlOptions{
			CacheControl: anthropic.CacheControl{Type: "ephemeral"},
		},
		bedrock.Name: &anthropic.ProviderCacheControlOptions{
			CacheControl: anthropic.CacheControl{Type: "ephemeral"},
		},
		vercel.Name: &anthropic.ProviderCacheControlOptions{
			CacheControl: anthropic.CacheControl{Type: "ephemeral"},
		},
	}
}

func (a *sessionAgent) createUserMessage(ctx context.Context, call SessionAgentCall) (message.Message, error) {
	parts := []message.ContentPart{message.TextContent{Text: call.Prompt}}
	var attachmentParts []message.ContentPart
	for _, attachment := range call.Attachments {
		attachmentParts = append(attachmentParts, message.BinaryContent{Path: attachment.FilePath, MIMEType: attachment.MimeType, Data: attachment.Content})
	}
	parts = append(parts, attachmentParts...)
	msg, err := a.messages.Create(ctx, call.SessionID, message.CreateMessageParams{
		Role:  message.User,
		Parts: parts,
	})
	if err != nil {
		return message.Message{}, fmt.Errorf("failed to create user message: %w", err)
	}
	return msg, nil
}

func (a *sessionAgent) preparePrompt(msgs []message.Message, attachments ...message.Attachment) ([]fantasy.Message, []fantasy.FilePart) {
	var history []fantasy.Message
	if !a.isSubAgent {
		history = append(history, fantasy.NewUserMessage(
			fmt.Sprintf("<system_reminder>%s</system_reminder>",
				`This is a reminder that your todo list is currently empty. DO NOT mention this to the user explicitly because they are already aware.
If you are working on tasks that would benefit from a todo list please use the "todos" tool to create one.
If not, please feel free to ignore. Again do not mention this message to the user.`,
			),
		))
	}
	for _, m := range msgs {
		if len(m.Parts) == 0 {
			continue
		}
		// Assistant message without content or tool calls (cancelled before it
		// returned anything).
		if m.Role == message.Assistant && len(m.ToolCalls()) == 0 && m.Content().Text == "" && m.ReasoningContent().String() == "" {
			continue
		}
		history = append(history, m.ToAIMessage()...)
	}

	var files []fantasy.FilePart
	for _, attachment := range attachments {
		if attachment.IsText() {
			continue
		}
		files = append(files, fantasy.FilePart{
			Filename:  attachment.FileName,
			Data:      attachment.Content,
			MediaType: attachment.MimeType,
		})
	}

	return history, files
}

// estimateInputTokens approximates token count from character data (~4 chars per token).
func estimateInputTokens(text string) int64 {
	return int64(utf8.RuneCountInString(text) / 4)
}

// estimateHistoryTokens estimates total input tokens for history + prompt + system + files.
func estimateHistoryTokens(history []fantasy.Message, prompt, systemPrompt string, filesSize int) int64 {
	historyJSON, err := json.Marshal(history)
	if err != nil {
		return 0
	}
	totalChars := len(historyJSON) + utf8.RuneCountInString(prompt) + utf8.RuneCountInString(systemPrompt) + filesSize
	return int64(totalChars / 4)
}

// isRetryableStreamError returns true if the error represents a transient
// failure that is worth retrying: SSE idle timeouts, context deadlines,
// HTTP 429 rate limits, HTTP 5xx from the provider, network errors, and
// unexpected EOFs.
func isRetryableStreamError(err error) bool {
	if err == nil {
		return false
	}

	var idleErr *StreamIdleTimeoutError
	if errors.As(err, &idleErr) {
		return true
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}

	var providerErr *fantasy.ProviderError
	if errors.As(err, &providerErr) {
		if providerErr.StatusCode >= 500 && providerErr.StatusCode < 600 {
			return true
		}
		if providerErr.StatusCode == 429 {
			return true
		}
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}

	if errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}

	return false
}

// isRateLimitOrTransientError checks whether an error is a transient
// failure suitable for retry at the agent-tool layer. This covers 429
// rate limits, 5xx server errors, network errors, idle timeouts, and
// unexpected EOFs.
func isRateLimitOrTransientError(err error) bool {
	if err == nil {
		return false
	}

	var providerErr *fantasy.ProviderError
	if errors.As(err, &providerErr) {
		if providerErr.StatusCode == 429 {
			return true
		}
		if providerErr.StatusCode >= 500 && providerErr.StatusCode < 600 {
			return true
		}
	}

	var idleErr *StreamIdleTimeoutError
	if errors.As(err, &idleErr) {
		return true
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}

	if errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}

	return false
}

// isContextOverflowError returns true if the error is a provider 400
// indicating the request exceeded the model's context window.
func isContextOverflowError(err error) bool {
	var providerErr *fantasy.ProviderError
	if !errors.As(err, &providerErr) || providerErr.StatusCode != 400 {
		return false
	}
	msg := strings.ToLower(providerErr.Message)
	return strings.Contains(msg, "context") ||
		strings.Contains(msg, "token") ||
		strings.Contains(msg, "too long") ||
		strings.Contains(msg, "maximum") ||
		strings.Contains(msg, "exceeded") ||
		strings.Contains(msg, "too many")
}

func (a *sessionAgent) getSessionMessages(ctx context.Context, session session.Session) ([]message.Message, error) {
	msgs, err := a.messages.List(ctx, session.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to list messages: %w", err)
	}

	if session.SummaryMessageID != "" {
		summaryMsgIndex := -1
		for i, msg := range msgs {
			if msg.ID == session.SummaryMessageID {
				summaryMsgIndex = i
				break
			}
		}
		if summaryMsgIndex != -1 {
			msgs = msgs[summaryMsgIndex:]
			msgs[0].Role = message.User
		}
	}
	return msgs, nil
}

// generateTitle generates a session titled based on the initial prompt.
func (a *sessionAgent) generateTitle(ctx context.Context, sessionID string, userPrompt string) {
	if userPrompt == "" {
		return
	}

	smallModel := a.smallModel.Get()
	largeModel := a.largeModel.Get()
	systemPromptPrefix := a.systemPromptPrefix.Get()

	var maxOutputTokens int64 = 40
	if smallModel.CatwalkCfg.CanReason {
		maxOutputTokens = smallModel.CatwalkCfg.DefaultMaxTokens
	}

	newAgent := func(m fantasy.LanguageModel, p []byte, tok int64) fantasy.Agent {
		return fantasy.NewAgent(m,
			fantasy.WithSystemPrompt(string(p)+"\n /no_think"),
			fantasy.WithMaxOutputTokens(tok),
		)
	}

	streamCall := fantasy.AgentStreamCall{
		Prompt: fmt.Sprintf("Generate a concise title for the following content:\n\n%s\n <think>\n\n</think>", userPrompt),
		PrepareStep: func(callCtx context.Context, opts fantasy.PrepareStepFunctionOptions) (_ context.Context, prepared fantasy.PrepareStepResult, err error) {
			prepared.Messages = opts.Messages
			if systemPromptPrefix != "" {
				prepared.Messages = append([]fantasy.Message{
					fantasy.NewSystemMessage(systemPromptPrefix),
				}, prepared.Messages...)
			}
			return callCtx, prepared, nil
		},
	}

	// Use the small model to generate the title.
	model := smallModel
	agent := newAgent(model.Model, titlePrompt, maxOutputTokens)
	resp, err := agent.Stream(ctx, streamCall)
	if err == nil {
		// We successfully generated a title with the small model.
		slog.Debug("Generated title with small model")
	} else {
		// It didn't work. Let's try with the big model.
		slog.Error("Error generating title with small model; trying big model", "err", err)
		model = largeModel
		agent = newAgent(model.Model, titlePrompt, maxOutputTokens)
		resp, err = agent.Stream(ctx, streamCall)
		if err == nil {
			slog.Debug("Generated title with large model")
		} else {
			// Welp, the large model didn't work either. Use the default
			// session name and return.
			slog.Error("Error generating title with large model", "err", err)
			saveErr := a.sessions.UpdateTitleAndUsage(ctx, sessionID, defaultSessionName, 0, 0, 0)
			if saveErr != nil {
				slog.Error("Failed to save session title and usage", "error", saveErr)
			}
			return
		}
	}

	if resp == nil {
		// Actually, we didn't get a response so we can't. Use the default
		// session name and return.
		slog.Error("Response is nil; can't generate title")
		saveErr := a.sessions.UpdateTitleAndUsage(ctx, sessionID, defaultSessionName, 0, 0, 0)
		if saveErr != nil {
			slog.Error("Failed to save session title and usage", "error", saveErr)
		}
		return
	}

	// Clean up title.
	var title string
	title = strings.ReplaceAll(resp.Response.Content.Text(), "\n", " ")

	// Remove thinking tags if present.
	title = thinkTagRegex.ReplaceAllString(title, "")

	title = strings.TrimSpace(title)
	title = cmp.Or(title, defaultSessionName)

	// Calculate usage and cost.
	var openrouterCost *float64
	for _, step := range resp.Steps {
		stepCost := a.openrouterCost(step.ProviderMetadata)
		if stepCost != nil {
			newCost := *stepCost
			if openrouterCost != nil {
				newCost += *openrouterCost
			}
			openrouterCost = &newCost
		}
	}

	modelConfig := model.CatwalkCfg
	cost := modelConfig.CostPer1MInCached/1e6*float64(resp.TotalUsage.CacheCreationTokens) +
		modelConfig.CostPer1MOutCached/1e6*float64(resp.TotalUsage.CacheReadTokens) +
		modelConfig.CostPer1MIn/1e6*float64(resp.TotalUsage.InputTokens) +
		modelConfig.CostPer1MOut/1e6*float64(resp.TotalUsage.OutputTokens)

	// Use override cost if available (e.g., from OpenRouter).
	if openrouterCost != nil {
		cost = *openrouterCost
	}

	promptTokens := resp.TotalUsage.InputTokens + resp.TotalUsage.CacheCreationTokens
	completionTokens := resp.TotalUsage.OutputTokens

	// Atomically update only title and usage fields to avoid overriding other
	// concurrent session updates.
	saveErr := a.sessions.UpdateTitleAndUsage(ctx, sessionID, title, promptTokens, completionTokens, cost)
	if saveErr != nil {
		slog.Error("Failed to save session title and usage", "error", saveErr)
		return
	}
}

func (a *sessionAgent) openrouterCost(metadata fantasy.ProviderMetadata) *float64 {
	openrouterMetadata, ok := metadata[openrouter.Name]
	if !ok {
		return nil
	}

	opts, ok := openrouterMetadata.(*openrouter.ProviderMetadata)
	if !ok {
		return nil
	}
	return &opts.Usage.Cost
}

func (a *sessionAgent) updateSessionUsage(model Model, session *session.Session, usage fantasy.Usage, overrideCost *float64) {
	modelConfig := model.CatwalkCfg
	cost := modelConfig.CostPer1MInCached/1e6*float64(usage.CacheCreationTokens) +
		modelConfig.CostPer1MOutCached/1e6*float64(usage.CacheReadTokens) +
		modelConfig.CostPer1MIn/1e6*float64(usage.InputTokens) +
		modelConfig.CostPer1MOut/1e6*float64(usage.OutputTokens)

	a.eventTokensUsed(session.ID, model, usage, cost)

	if overrideCost != nil {
		session.Cost += *overrideCost
	} else {
		session.Cost += cost
	}

	session.CompletionTokens = usage.OutputTokens
	session.PromptTokens = usage.InputTokens + usage.CacheReadTokens
}

func (a *sessionAgent) Cancel(sessionID string) {
	// Cancel regular requests. Don't use Take() here - we need the entry to
	// remain in activeRequests so IsBusy() returns true until the goroutine
	// fully completes (including error handling that may access the DB).
	// The defer in processRequest will clean up the entry.
	if cancel, ok := a.activeRequests.Get(sessionID); ok && cancel != nil {
		slog.Debug("Request cancellation initiated", "session_id", sessionID)
		cancel()
	}

	// Also check for summarize requests.
	if cancel, ok := a.activeRequests.Get(sessionID + "-summarize"); ok && cancel != nil {
		slog.Debug("Summarize cancellation initiated", "session_id", sessionID)
		cancel()
	}

	if a.QueuedPrompts(sessionID) > 0 {
		slog.Debug("Clearing queued prompts", "session_id", sessionID)
		a.messageQueue.Del(sessionID)
	}
}

func (a *sessionAgent) ClearQueue(sessionID string) {
	if a.QueuedPrompts(sessionID) > 0 {
		slog.Debug("Clearing queued prompts", "session_id", sessionID)
		a.messageQueue.Del(sessionID)
	}
}

func (a *sessionAgent) CancelAll() {
	if !a.IsBusy() {
		return
	}
	for key := range a.activeRequests.Seq2() {
		a.Cancel(key) // key is sessionID
	}

	timeout := time.After(30 * time.Second)
	for a.IsBusy() {
		select {
		case <-timeout:
			slog.Warn("CancelAll timed out, force clearing active requests")
			for key := range a.activeRequests.Seq2() {
				a.activeRequests.Del(key)
			}
			return
		default:
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func (a *sessionAgent) IsBusy() bool {
	var busy bool
	for cancelFunc := range a.activeRequests.Seq() {
		if cancelFunc != nil {
			busy = true
			break
		}
	}
	return busy
}

func (a *sessionAgent) IsSessionBusy(sessionID string) bool {
	_, busy := a.activeRequests.Get(sessionID)
	return busy
}

func (a *sessionAgent) QueuedPrompts(sessionID string) int {
	l, ok := a.messageQueue.Get(sessionID)
	if !ok {
		return 0
	}
	return len(l)
}

func (a *sessionAgent) QueuedPromptsList(sessionID string) []string {
	l, ok := a.messageQueue.Get(sessionID)
	if !ok {
		return nil
	}
	prompts := make([]string, len(l))
	for i, call := range l {
		prompts[i] = call.Prompt
	}
	return prompts
}

func (a *sessionAgent) SetModels(large Model, small Model) {
	a.largeModel.Set(large)
	a.smallModel.Set(small)
}

func (a *sessionAgent) SetTools(tools []fantasy.AgentTool) {
	a.tools.SetSlice(tools)
}

func (a *sessionAgent) SetSystemPrompt(systemPrompt string) {
	a.systemPrompt.Set(systemPrompt)
}

func (a *sessionAgent) Model() Model {
	return a.largeModel.Get()
}

// convertToToolResult converts a fantasy tool result to a message tool result.
func (a *sessionAgent) convertToToolResult(result fantasy.ToolResultContent) message.ToolResult {
	baseResult := message.ToolResult{
		ToolCallID: result.ToolCallID,
		Name:       result.ToolName,
		Metadata:   result.ClientMetadata,
	}

	switch result.Result.GetType() {
	case fantasy.ToolResultContentTypeText:
		if r, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentText](result.Result); ok {
			baseResult.Content = r.Text
		}
	case fantasy.ToolResultContentTypeError:
		if r, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentError](result.Result); ok {
			baseResult.Content = r.Error.Error()
			baseResult.IsError = true
		}
	case fantasy.ToolResultContentTypeMedia:
		if r, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentMedia](result.Result); ok {
			content := r.Text
			if content == "" {
				content = fmt.Sprintf("Loaded %s content", r.MediaType)
			}
			baseResult.Content = content
			baseResult.Data = r.Data
			baseResult.MIMEType = r.MediaType
		}
	}

	return baseResult
}

// workaroundProviderMediaLimitations converts media content in tool results to
// user messages for providers that don't natively support images in tool results.
//
// Problem: OpenAI, Google, OpenRouter, and other OpenAI-compatible providers
// don't support sending images/media in tool result messages - they only accept
// text in tool results. However, they DO support images in user messages.
//
// If we send media in tool results to these providers, the API returns an error.
//
// Solution: For these providers, we:
//  1. Replace the media in the tool result with a text placeholder
//  2. Inject a user message immediately after with the image as a file attachment
//  3. This maintains the tool execution flow while working around API limitations
//
// Anthropic and Bedrock support images natively in tool results, so we skip
// this workaround for them.
//
// Example transformation:
//
//	BEFORE: [tool result: image data]
//	AFTER:  [tool result: "Image loaded - see attached"], [user: image attachment]
func (a *sessionAgent) workaroundProviderMediaLimitations(messages []fantasy.Message, largeModel Model) []fantasy.Message {
	providerSupportsMedia := largeModel.ModelCfg.Provider == string(catwalk.InferenceProviderAnthropic) ||
		largeModel.ModelCfg.Provider == string(catwalk.InferenceProviderBedrock)

	if providerSupportsMedia {
		return messages
	}

	convertedMessages := make([]fantasy.Message, 0, len(messages))

	for _, msg := range messages {
		if msg.Role != fantasy.MessageRoleTool {
			convertedMessages = append(convertedMessages, msg)
			continue
		}

		textParts := make([]fantasy.MessagePart, 0, len(msg.Content))
		var mediaFiles []fantasy.FilePart

		for _, part := range msg.Content {
			toolResult, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part)
			if !ok {
				textParts = append(textParts, part)
				continue
			}

			if media, ok := fantasy.AsToolResultOutputType[fantasy.ToolResultOutputContentMedia](toolResult.Output); ok {
				decoded, err := base64.StdEncoding.DecodeString(media.Data)
				if err != nil {
					slog.Warn("Failed to decode media data", "error", err)
					textParts = append(textParts, part)
					continue
				}

				mediaFiles = append(mediaFiles, fantasy.FilePart{
					Data:      decoded,
					MediaType: media.MediaType,
					Filename:  fmt.Sprintf("tool-result-%s", toolResult.ToolCallID),
				})

				textParts = append(textParts, fantasy.ToolResultPart{
					ToolCallID: toolResult.ToolCallID,
					Output: fantasy.ToolResultOutputContentText{
						Text: "[Image/media content loaded - see attached file]",
					},
					ProviderOptions: toolResult.ProviderOptions,
				})
			} else {
				textParts = append(textParts, part)
			}
		}

		convertedMessages = append(convertedMessages, fantasy.Message{
			Role:    fantasy.MessageRoleTool,
			Content: textParts,
		})

		if len(mediaFiles) > 0 {
			convertedMessages = append(convertedMessages, fantasy.NewUserMessage(
				"Here is the media content from the tool result:",
				mediaFiles...,
			))
		}
	}

	return convertedMessages
}

// buildSummaryPrompt constructs the prompt text for session summarization.
func buildSummaryPrompt(todos []session.Todo) string {
	var sb strings.Builder
	sb.WriteString("Provide a detailed summary of our conversation above.")
	if len(todos) > 0 {
		sb.WriteString("\n\n## Current Todo List\n\n")
		for _, t := range todos {
			fmt.Fprintf(&sb, "- [%s] %s\n", t.Status, t.Content)
		}
		sb.WriteString("\nInclude these tasks and their statuses in your summary. ")
		sb.WriteString("Instruct the resuming assistant to use the `todos` tool to continue tracking progress on these tasks.")
	}
	return sb.String()
}
