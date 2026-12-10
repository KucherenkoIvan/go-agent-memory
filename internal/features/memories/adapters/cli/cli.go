// Package cli is the command-line transport adapter (cobra) for shell-out
// agents and scripts. Agent contract: stable JSON on stdout when it is not a
// TTY (or --output json), exit code 0 on success / 1 on any error with a
// machine-readable error JSON, and never a prompt.
package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/ports"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/application/usecases/managememories"
	"github.com/KucherenkoIvan/go-agent-memory/internal/features/memories/domain"
	"github.com/KucherenkoIvan/go-agent-memory/internal/shared/infra/cliout"
)

// Connect is provided by the composition root: it opens the backend (local
// file or remote client) and returns the facade plus a cleanup.
type Connect func(ctx context.Context) (memories.Backend, func(), error)

type options struct {
	output string // auto|json|text
	source string
}

// New builds the root command: the `memory` block, prompt, remote, and
// whatever the composition root hooks in via extra (run, server).
func New(version string, connect Connect, extra ...*cobra.Command) *cobra.Command {
	opts := &options{}

	root := &cobra.Command{
		Use:           "recall",
		Short:         "Harness-agnostic memory for AI agents",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVar(&opts.output, "output", "auto", "output format: auto|json|text")
	root.PersistentFlags().StringVar(&opts.source, "source", "", "your model, e.g. claude-opus-5-5 (default: the harness, else cli)")

	// -v prints the version; completion works but stays out of the listing.
	root.Flags().BoolP("version", "v", false, "print version information")
	root.CompletionOptions.HiddenDefaultCmd = true

	withService := func(run func(cmd *cobra.Command, args []string, svc memories.Service) error) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, args []string) error {
			backend, cleanup, err := connect(cmd.Context())
			if err != nil {
				return err
			}
			defer cleanup()
			return run(cmd, args, backend.As(cliCaller()))
		}
	}

	root.AddCommand(
		memoryCmd(opts, withService),
		promptCmd(),
		remoteCmd(opts),
	)
	root.AddCommand(extra...)

	// `recall help x` keeps working, but the listing shows only real
	// commands: cobra's default template force-includes help by name, so
	// strip that special case (a cobra rewording makes this a no-op).
	root.SetUsageTemplate(strings.Replace(root.UsageTemplate(),
		`(or .IsAvailableCommand (eq .Name "help"))`, ".IsAvailableCommand", 1))
	root.InitDefaultHelpCmd()
	for _, sub := range root.Commands() {
		if sub.Name() == "help" {
			sub.Hidden = true
		}
	}
	return root
}

// memoryCmd groups everything that touches memories themselves.
func memoryCmd(opts *options, withService func(func(*cobra.Command, []string, memories.Service) error) func(*cobra.Command, []string) error) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "memory",
		Short: "Store, search, read, rate, delete, and pack memories",
	}
	cmd.AddCommand(
		storeCmd(opts, withService),
		searchCmd(opts, withService),
		getCmd(opts, withService),
		rateCmd(opts, withService),
		deleteCmd(opts, withService),
		packCmd(withService),
	)
	return cmd
}

func storeCmd(opts *options, withService func(func(*cobra.Command, []string, memories.Service) error) func(*cobra.Command, []string) error) *cobra.Command {
	var (
		summary, supersedes string
		keywords            []string
		ttlHours            int
	)
	cmd := &cobra.Command{
		Use:   "store [content]",
		Short: "Store a memory (content from the argument or stdin)",
		Args:  cobra.MaximumNArgs(1),
		RunE: withService(func(cmd *cobra.Command, args []string, svc memories.Service) error {
			content, err := contentFrom(args, cmd.InOrStdin())
			if err != nil {
				return err
			}
			id, err := svc.Store(cmd.Context(), managememories.StoreInput{
				Content: content, Summary: summary, Keywords: keywords,
				Source: opts.source, TTLHours: ttlHours, Supersedes: supersedes,
			})
			if err != nil {
				return err
			}
			return emit(cmd, opts, map[string]string{"id": string(id)}, "stored "+string(id))
		}),
	}
	cmd.Flags().StringVarP(&summary, "summary", "s", "", "one-line summary (required)")
	cmd.Flags().StringArrayVarP(&keywords, "keyword", "k", nil, "keyword (repeatable, at least one); kind:fact, project:x, task:y are conventions")
	cmd.Flags().IntVar(&ttlHours, "ttl", 0, "how long this stays useful, in hours (required; e.g. 720 = 30 days, 8760 = a year)")
	cmd.Flags().StringVar(&supersedes, "supersedes", "", "id of the memory this one corrects")
	_ = cmd.MarkFlagRequired("summary")
	_ = cmd.MarkFlagRequired("keyword")
	_ = cmd.MarkFlagRequired("ttl")
	return cmd
}

func searchCmd(opts *options, withService func(func(*cobra.Command, []string, memories.Service) error) func(*cobra.Command, []string) error) *cobra.Command {
	var (
		text, since, until, order string
		limit, offset             int
		all, and                  bool
	)
	cmd := &cobra.Command{
		Use:   "search [keyword]...",
		Short: "Search memories — keywords OR-match and boost rank, like pack",
		Long: `Search memories and print ranked summaries.

Positional arguments are keywords: any may match, and every additional
match boosts a memory's rank (the same semantics pack uses). --text
layers a full-text query over the keyword results. No arguments at all
returns the recent timeline. Conventional prefixes are ordinary keywords:
kind:decision, project:myapp, task:lint.

--offset pages through results (ordering is stable — pages never
duplicate or drop rows); --order swaps relevance ranking for a display
order: created_asc, created_desc, rating_asc, rating_desc, reads_asc,
reads_desc.`,
		RunE: withService(func(cmd *cobra.Command, args []string, svc memories.Service) error {
			filters := ports.SearchFilters{Query: text, Limit: limit, Offset: offset, Order: order, IncludeDead: all}
			if and {
				filters.Keywords = args
			} else {
				filters.KeywordsAny = args
			}
			var err error
			if filters.Since, err = parseTimeFlag(since); err != nil {
				return err
			}
			if filters.Until, err = parseTimeFlag(until); err != nil {
				return err
			}
			page, err := svc.Search(cmd.Context(), filters)
			if err != nil {
				return err
			}
			return emit(cmd, opts, map[string]any{"results": page.Results, "total": page.Total},
				formatResults(page.Results)+fmt.Sprintf("\n%d total", page.Total))
		}),
	}
	cmd.Flags().StringVar(&text, "text", "", "full-text query layered on the keyword results")
	cmd.Flags().BoolVar(&and, "and", false, "require every keyword to match instead of any")
	cmd.Flags().StringVar(&since, "since", "", "created after (RFC3339 or YYYY-MM-DD)")
	cmd.Flags().StringVar(&until, "until", "", "created before (RFC3339 or YYYY-MM-DD)")
	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "max results (default 20)")
	cmd.Flags().IntVar(&offset, "offset", 0, "ranked rows to skip — pagination")
	cmd.Flags().StringVar(&order, "order", "", "display order instead of relevance: created_asc|created_desc|rating_asc|rating_desc|reads_asc|reads_desc")
	cmd.Flags().BoolVar(&all, "all", false, "include superseded and expired")
	return cmd
}

func getCmd(opts *options, withService func(func(*cobra.Command, []string, memories.Service) error) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "get <id>...",
		Short: "Fetch full content — several ids in one call",
		Args:  cobra.MinimumNArgs(1),
		RunE: withService(func(cmd *cobra.Command, args []string, svc memories.Service) error {
			models := make([]*domain.MemoryReadModel, 0, len(args))
			texts := make([]string, 0, len(args))
			for _, id := range args {
				model, err := svc.Get(cmd.Context(), domain.MemoryID(id))
				if err != nil {
					return err
				}
				models = append(models, model)
				texts = append(texts, formatMemory(model))
			}
			if len(models) == 1 {
				return emit(cmd, opts, models[0], texts[0]) // single id keeps the bare object
			}
			return emit(cmd, opts, map[string]any{"memories": models}, strings.Join(texts, "\n\n---\n\n"))
		}),
	}
}

func formatMemory(m *domain.MemoryReadModel) string {
	return fmt.Sprintf("%s\nid: %s · %s · keywords: %s\n\n%s",
		m.Summary, m.ID, m.CreatedAt.Format("2006-01-02"),
		strings.Join(m.Keywords, ", "), m.Content)
}

func rateCmd(opts *options, withService func(func(*cobra.Command, []string, memories.Service) error) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "rate <id>... <up|down>",
		Short: "Rate memories after using them — ratings drive ranking",
		Args:  cobra.MinimumNArgs(2),
		RunE: withService(func(cmd *cobra.Command, args []string, svc memories.Service) error {
			ids, verdict := args[:len(args)-1], args[len(args)-1]
			if verdict != "up" && verdict != "down" {
				return fmt.Errorf("verdict must be up or down, got %q", verdict)
			}
			for _, id := range ids {
				if err := svc.Rate(cmd.Context(), domain.MemoryID(id), verdict == "up"); err != nil {
					return err
				}
			}
			return emit(cmd, opts, map[string]bool{"ok": true}, fmt.Sprintf("rated %d %s", len(ids), verdict))
		}),
	}
}

func deleteCmd(opts *options, withService func(func(*cobra.Command, []string, memories.Service) error) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a memory for good — for notes that turned out wrong or obsolete",
		Long: `Delete a memory permanently. There is no undo and no confirmation
prompt (agent contract).

Delete is for knowledge that should not exist anymore: a note about code
that no longer exists, a decision that was reverted, a fact that was never
true. When the knowledge is still about something real but has changed,
store the new version with --supersedes instead — the old one keeps its
history and leaves default search on its own.`,
		Args: cobra.ExactArgs(1),
		RunE: withService(func(cmd *cobra.Command, args []string, svc memories.Service) error {
			if err := svc.Delete(cmd.Context(), domain.MemoryID(args[0])); err != nil {
				return err
			}
			return emit(cmd, opts, map[string]bool{"ok": true}, "deleted "+args[0])
		}),
	}
}

func packCmd(withService func(func(*cobra.Command, []string, memories.Service) error) func(*cobra.Command, []string) error) *cobra.Command {
	var (
		text   string
		budget int
	)
	cmd := &cobra.Command{
		Use:   "pack <keyword>...",
		Short: "Assemble top-ranked memories into one context block",
		Long: `Assemble the top-ranked memories for the keywords into one markdown
block within a character budget — the session bootstrap.

Keywords OR-match: throw in every candidate topic; memories matching
more of them rank higher. --text layers a full-text query on top.`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 && text == "" {
				return fmt.Errorf("give at least one keyword (or --text)")
			}
			return nil
		},
		RunE: withService(func(cmd *cobra.Command, args []string, svc memories.Service) error {
			pack, err := svc.Recall(cmd.Context(), args, text, budget)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), pack) // always the raw block — it IS the machine format
			return nil
		}),
	}
	cmd.Flags().StringVar(&text, "text", "", "full-text query layered on the keyword results")
	cmd.Flags().IntVar(&budget, "budget", 0, "character budget (default 4000)")
	return cmd
}

func promptCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "prompt",
		Short: "Print the usage instructions block for AGENTS.md/CLAUDE.md files",
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), agentPrompt)
			return nil
		},
	}
}

// Execute runs the root command and renders errors per the agent contract.
func Execute(root *cobra.Command) int {
	if err := root.Execute(); err != nil {
		payload, _ := json.Marshal(map[string]string{"error": err.Error()})
		fmt.Fprintln(os.Stderr, string(payload))
		return 1
	}
	return 0
}

func emit(cmd *cobra.Command, opts *options, jsonValue any, text string) error {
	return cliout.Emit(cmd.OutOrStdout(), opts.output, jsonValue, text)
}

func formatResults(results []domain.SearchResult) string {
	if len(results) == 0 {
		return "no memories found"
	}
	var b strings.Builder
	for _, r := range results {
		fmt.Fprintf(&b, "%s  %s\n    %s · %s · ↑%d ↓%d\n",
			r.ID, r.Summary,
			r.CreatedAt.Format("2006-01-02"), strings.Join(r.Keywords, ", "), r.VotesUp, r.VotesDown)
	}
	return strings.TrimRight(b.String(), "\n")
}

func contentFrom(args []string, stdin io.Reader) (string, error) {
	if len(args) == 1 && args[0] != "-" {
		return args[0], nil
	}
	raw, err := io.ReadAll(stdin)
	if err != nil {
		return "", fmt.Errorf("reading content from stdin: %w", err)
	}
	return string(raw), nil
}

func parseTimeFlag(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, nil
	}
	t, err := time.Parse("2006-01-02", raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("time must be RFC3339 or YYYY-MM-DD, got %q", raw)
	}
	return t, nil
}

// cliCaller names the harness a shell-out came from: RECALL_CLIENT when the
// harness (or its config) sets it, else claude-code when Claude Code's own
// CLAUDECODE marker is in the environment — the same name its MCP handshake
// sends, so both faces count as one client.
func cliCaller() ports.Caller {
	caller := ports.Caller{Face: ports.FaceCLI, Client: ports.NormalizeClient(os.Getenv("RECALL_CLIENT"))}
	if caller.Client == "" && os.Getenv("CLAUDECODE") == "1" {
		caller.Client = "claude-code"
	}
	return caller
}
