// Command cara gives a coding task to DeepSeek Flash through the Respan gateway
// and lets it work on its own in a workspace directory.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/chaitu0608/cara/internal/agent"
	"github.com/chaitu0608/cara/internal/budget"
	"github.com/chaitu0608/cara/internal/llm"
	"github.com/chaitu0608/cara/internal/runlog"
	"github.com/chaitu0608/cara/internal/tools"
)

// Exit statuses.
const (
	exitCompleted  = 0
	exitUnfinished = 1 // the run started but the task was not completed
	exitSetup      = 2 // the run never started
)

type options struct {
	task, workspace, endpoint, runs, ledger string
	verify                                  string
	strict, existing                        bool
	maxTurns, maxOutput, contextThreshold   int
	budget                                  float64
	commandTimeout                          time.Duration
	deny                                    []string
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	opts, err := parseFlags(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return exitCompleted
	}
	if err != nil {
		fmt.Fprintln(stderr, "cara:", err)
		return exitSetup
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	summary, err := start(ctx, opts, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "cara:", err)
		return exitSetup
	}
	summary.Print(stdout)
	if summary.Result != agent.Completed {
		return exitUnfinished
	}
	return exitCompleted
}

func parseFlags(args []string, stderr io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("cara", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.task, "task", "", "file with the task for the model (required)")
	fs.StringVar(&o.workspace, "workspace", "", "directory to work in, outside this one; new or empty unless -existing is set (required)")
	fs.BoolVar(&o.existing, "existing", false, "work on the files already in the workspace")
	fs.StringVar(&o.endpoint, "endpoint", "gateway", "Respan endpoint: gateway or passthrough")
	fs.IntVar(&o.maxTurns, "max-turns", 150, "model replies before giving up")
	fs.IntVar(&o.maxOutput, "max-output-tokens", 16000, "output limit of one reply, reasoning included")
	fs.IntVar(&o.contextThreshold, "context-threshold", 150000, "compact the conversation at about this many tokens")
	fs.Float64Var(&o.budget, "budget", budget.TotalLimitUSD, "most this run may spend, in US dollars")
	fs.DurationVar(&o.commandTimeout, "command-timeout", 20*time.Minute, "longest a bash command may run")
	fs.StringVar(&o.verify, "verify", "", "shell command, run in the workspace, that must succeed before the task counts as complete")
	fs.BoolVar(&o.strict, "strict-usage", false, "stop when a reply's token usage is missing or inconsistent")
	fs.StringVar(&o.runs, "runs", "runs", "directory for run logs")
	fs.StringVar(&o.ledger, "ledger", "", "spending ledger shared by all runs (default ~/.cara/respan-spend.jsonl)")
	fs.Func("deny", "directory that commands may not read; can be repeated", func(p string) error {
		o.deny = append(o.deny, p)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	switch {
	case fs.NArg() > 0:
		return o, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case o.task == "" || o.workspace == "":
		return o, errors.New("-task and -workspace are required")
	case o.maxTurns <= 0 || o.maxOutput <= 0 || o.contextThreshold <= 0 || o.commandTimeout <= 0:
		return o, errors.New("-max-turns, -max-output-tokens, -context-threshold and -command-timeout must be positive")
	case o.contextThreshold > agent.MaxCompactAt:
		return o, fmt.Errorf("-context-threshold may be at most %d, or requests outgrow the model's context first", agent.MaxCompactAt)
	}
	if _, ok := llm.Endpoints[o.endpoint]; !ok {
		return o, fmt.Errorf("unknown endpoint %q", o.endpoint)
	}
	if o.ledger == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return o, err
		}
		o.ledger = filepath.Join(home, ".cara", "respan-spend.jsonl")
	}
	return o, nil
}

// start sets everything up and runs the agent. An error means nothing was sent.
func start(ctx context.Context, o options, stderr io.Writer) (*runlog.Summary, error) {
	task, err := os.ReadFile(o.task)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(task)) == "" {
		return nil, fmt.Errorf("task file %s is empty", o.task)
	}
	endpoint := llm.Endpoints[o.endpoint]
	client, err := llm.NewClient(endpoint)
	if err != nil {
		return nil, err
	}
	env, err := openWorkspace(o, stderr)
	if err != nil {
		return nil, err
	}
	defer env.Cleanup()
	ledger, err := budget.Open(o.ledger, o.budget)
	if err != nil {
		return nil, err
	}
	defer ledger.Close()
	log, err := runlog.Create(o.runs)
	if err != nil {
		return nil, err
	}

	a := agent.Agent{
		Client: client, Tools: env, Ledger: ledger, Log: log, Progress: stderr, StrictUsage: o.strict, Verify: o.verify,
		MaxTurns: o.maxTurns, MaxOutputTokens: o.maxOutput, CompactAt: o.contextThreshold, RetryDelay: 5 * time.Second,
	}
	summary := a.Run(ctx, string(task))
	summary.Endpoint, summary.Model, summary.Revision = endpoint.BaseURL, endpoint.Model, revision()
	if err := log.Finish(summary); err != nil {
		summary.Result, summary.Reason = agent.Stopped, err.Error()
	}
	fmt.Fprintf(stderr, "logs: %s\n", log.Dir)
	return &summary, nil
}

// revision is the commit this program was built from, or "" when unknown.
func revision() string {
	info, _ := debug.ReadBuildInfo()
	if info == nil {
		return ""
	}
	rev := ""
	for _, s := range info.Settings {
		switch {
		case s.Key == "vcs.revision":
			rev = s.Value
		case s.Key == "vcs.modified" && s.Value == "true":
			rev += " with changes"
		}
	}
	return rev
}

// openWorkspace prepares the directory the model works in. It must start empty,
// so that everything in it afterwards was made by this run, unless the user asks
// for work on existing files.
func openWorkspace(o options, stderr io.Writer) (*tools.Env, error) {
	if err := os.MkdirAll(o.workspace, 0o755); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(o.workspace)
	if err != nil {
		return nil, err
	}
	if len(entries) > 0 && !o.existing {
		return nil, fmt.Errorf("workspace %s is not empty; use -existing to work on what is there", o.workspace)
	}
	env, err := tools.NewEnv(o.workspace)
	if err != nil {
		return nil, err
	}
	env.MaxTimeout = o.commandTimeout
	env.DefaultTimeout = min(env.DefaultTimeout, o.commandTimeout)
	// Commands have no reason to read the harness itself or its logs.
	env.Sandbox, err = tools.NewSandbox(env.Root, append(o.deny, "."))
	if err != nil {
		return nil, err
	}
	if env.Sandbox == nil {
		fmt.Fprintln(stderr, "warning: no sandbox on this system; commands run with your full permissions")
	}
	return env, nil
}
