package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"

	"charm.land/log/v2"
	"github.com/charmbracelet/crush/internal/event"
	"github.com/spf13/cobra"
)

var runCmd = &cobra.Command{
	Use:   "run [prompt...]",
	Short: "Run a single non-interactive prompt",
	Long: `Run a single prompt in non-interactive mode and exit.
The prompt can be provided as arguments or piped from stdin.

Use -h or --help to list all options and their descriptions:
  crush run -h
  crush run --help

Options (also shown by -h/--help):
  -q, --quiet         Hide the spinner during generation.
  -v, --verbose       Show detailed logs.
  --workflow          Workflow mode: the agent follows your instructions until
                      the task is fully complete, with automatic continuation
                      and configurable timeouts/retries (see config options).
                      Use when your prompt describes a full multi-step task.
  --engine FILE       Engine mode: execute a YAML workflow definition with
                      phase isolation, validation, and feedback-driven retries.
  -m, --model         Model to use (e.g. 'model' or 'provider/model').
  --small-model       Small model; defaults to the provider default if not set.`,
	Example: `
# Run a simple prompt
crush run Explain the use of context in Go

# Pipe input from stdin
curl https://charm.land | crush run "Summarize this website"

# Read from a file
crush run "What is this code doing?" <<< prrr.go

# Workflow mode: run until the full task is done (with continuation and timeouts)
crush run --workflow "Complete the steps in docs/workflow/agentic-code-assurance/1-code-cognition/Workflow.md"

# Engine mode: execute a structured YAML workflow with validation
crush run --engine workflow.yaml "Analyze the project"

# Quiet (hide spinner) or verbose (show logs)
crush run --quiet "Generate a README for this project"
crush run --verbose "Generate a README for this project"

# Use a specific model
crush run -m gpt-4o "Review the main function"
  `,
	RunE: func(cmd *cobra.Command, args []string) error {
		quiet, _ := cmd.Flags().GetBool("quiet")
		verbose, _ := cmd.Flags().GetBool("verbose")
		workflow, _ := cmd.Flags().GetBool("workflow")
		engineFile, _ := cmd.Flags().GetString("engine")
		largeModel, _ := cmd.Flags().GetString("model")
		smallModel, _ := cmd.Flags().GetString("small-model")

		// Cancel on SIGINT or SIGTERM.
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, os.Kill)
		defer cancel()

		app, err := setupApp(cmd)
		if err != nil {
			return err
		}
		defer app.Shutdown()

		if !app.Config().IsConfigured() {
			return fmt.Errorf("no providers configured - please run 'crush' to set up a provider interactively")
		}

		if verbose {
			slog.SetDefault(slog.New(log.New(os.Stderr)))
		}

		prompt := strings.Join(args, " ")

		prompt, err = MaybePrependStdin(prompt)
		if err != nil {
			slog.Error("Failed to read from stdin", "error", err)
			return err
		}

		if prompt == "" {
			return fmt.Errorf("no prompt provided")
		}

		runCtx := ctx
		if t := app.Config().GetRunTimeout(); t > 0 {
			var runCancel context.CancelFunc
			runCtx, runCancel = context.WithTimeout(ctx, t)
			defer runCancel()
		}

		event.SetNonInteractive(true)
		event.AppInitialized()

		if engineFile != "" {
			return app.RunEngine(runCtx, os.Stdout, prompt, engineFile, largeModel, smallModel, quiet || verbose)
		}

		return app.RunNonInteractive(runCtx, os.Stdout, prompt, largeModel, smallModel, workflow, quiet || verbose)
	},
	PostRun: func(cmd *cobra.Command, args []string) {
		event.AppExited()
	},
}

func init() {
	runCmd.Flags().BoolP("quiet", "q", false, "Hide spinner")
	runCmd.Flags().BoolP("verbose", "v", false, "Show logs")
	runCmd.Flags().Bool("workflow", false, "Run in workflow mode: follow user instructions to completion with continuation and timeouts")
	runCmd.Flags().String("engine", "", "Run in engine mode with the specified YAML workflow file")
	runCmd.Flags().StringP("model", "m", "", "Model to use. Accepts 'model' or 'provider/model' to disambiguate models with the same name across providers")
	runCmd.Flags().String("small-model", "", "Small model to use. If not provided, uses the default small model for the provider")
}
