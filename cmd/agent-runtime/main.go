// Command agent-runtime is the single-binary personal agent execution engine.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/medivhc/agent-runtime/internal/api"
	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/config"
	"github.com/medivhc/agent-runtime/internal/engine"
	"github.com/medivhc/agent-runtime/internal/errs"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/provider/openai"
	"github.com/medivhc/agent-runtime/internal/sandbox"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/store"
	"github.com/medivhc/agent-runtime/internal/tools"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

const version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "agent-runtime:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		usage()
		return nil
	}

	switch args[0] {
	case "serve", "run", "replay", "doctor":
		if err := tracing.Init(tracing.FromEnv()); err != nil {
			return err
		}
		defer func() { _ = tracing.Close() }()
		tracing.Event(context.Background(), tracing.LevelInfo, "process.start",
			tracing.Str("command", args[0]),
			tracing.Str("version", version),
		)
	}

	switch args[0] {
	case "serve":
		return runServe(args[1:])
	case "run":
		return runOnce(args[1:])
	case "replay":
		return runReplay(args[1:])
	case "doctor":
		return runDoctor(args[1:])
	case "__sandbox-exec":
		return sandbox.RunHelperFromArgs(args[1:])
	case "version", "-version", "--version":
		fmt.Println(version)
		return nil
	case "help", "-h", "--help":
		usage()
		return nil
	default:
		usage()
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage: agent-runtime <serve|run|replay|doctor|version> [flags]

  serve    run the HTTP API and engine
  run      run one task in a workspace
  replay   replay a stored session transcript
  doctor   check database, vault and sandbox capabilities
`)
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to config.json")
	allowRemote := fs.Bool("allow-remote", false, "allow listening on a non-loopback address")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if !*allowRemote && !isLoopbackListen(cfg.Listen) {
		return fmt.Errorf("config: refusing non-loopback listen %q without --allow-remote", cfg.Listen)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dataDir := config.ExpandHome(cfg.DataDir)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("serve: create data dir: %w", err)
	}
	st, err := store.Open(ctx, filepath.Join(dataDir, "agent.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	token, err := config.EnsureAPIToken(dataDir)
	if err != nil {
		return err
	}

	ids := id.New()
	clk := clock.System{}
	repo := session.NewSQLRepository(st, ids, clk)
	sessions := session.NewManager(repo, ids, clk)
	logger := audit.NewLogger(st, tools.BasicRedactor{})

	prov, err := buildProvider(cfg)
	if err != nil {
		return err
	}
	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if err := tools.RegisterFileTools(registry, tools.FileToolOptions{
		MaxFileBytes: cfg.Sandbox.MaxFileBytes,
	}); err != nil {
		return fmt.Errorf("serve: register tools: %w", err)
	}
	runner, err := buildSandbox(cfg)
	if err != nil {
		return err
	}
	if runner != nil && len(cfg.Sandbox.CommandAllowlist) > 0 {
		if err := tools.RegisterCommandTool(registry, tools.CommandOptions{
			Runner:         runner,
			Allowlist:      cfg.Sandbox.CommandAllowlist,
			EnvAllowlist:   cfg.Sandbox.EnvAllowlist,
			MaxOutputBytes: cfg.Sandbox.MaxOutputBytes,
			Timeout:        cfg.Sandbox.MaxTimeout,
			Limits: sandbox.Limits{
				MemoryBytes:    cfg.Sandbox.MemoryBytes,
				CPUSeconds:     cfg.Sandbox.CPUSeconds,
				MaxProcesses:   cfg.Sandbox.MaxProcesses,
				MaxOpenFiles:   cfg.Sandbox.MaxOpenFiles,
				MaxFileBytes:   cfg.Sandbox.MaxFileBytes,
				MaxOutputBytes: cfg.Sandbox.MaxOutputBytes,
			},
		}); err != nil {
			return fmt.Errorf("serve: register run_command: %w", err)
		}
	}

	eng, err := engine.New(engine.Deps{
		Sessions: sessions,
		Provider: prov,
		Tools:    registry,
		Sandbox:  runner,
		Audit:    logger,
		Clock:    clk,
		Config: engine.Config{
			MaxTurnsPerSession:    cfg.Limits.MaxTurnsPerSession,
			MaxConcurrentSessions: cfg.Limits.MaxConcurrentSessions,
			MaxContextBytes:       cfg.Limits.MaxContextBytes,
			MaxToolResultBytes:    int(cfg.Limits.MaxToolResultBytes),
			DefaultToolTimeout:    cfg.Sandbox.MaxTimeout,
		},
	})
	if err != nil {
		return err
	}
	schemaVersion, _ := st.SchemaVersion(ctx)

	server := api.New(api.Deps{
		Engine:        eng,
		Sessions:      sessions,
		Audit:         logger,
		Idempotency:   api.NewIdempotencyStore(st),
		Token:         token,
		MaxBody:       cfg.Limits.MaxRequestBody,
		Version:       version,
		Commit:        version,
		SchemaVersion: schemaVersion,
	})

	go func() {
		if err := eng.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "agent-runtime: engine:", err)
		}
	}()

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("serve: listen %s: %w", cfg.Listen, err)
	}
	fmt.Fprintf(os.Stderr, "agent-runtime: listening on %s; token file %s\n",
		ln.Addr(), config.TokenPath(dataDir))
	return server.Serve(ctx, ln)
}

func buildSandbox(cfg *config.Config) (sandbox.Runner, error) {
	if !cfg.Sandbox.Enabled {
		return nil, nil
	}
	caps := sandbox.DetectCapabilities()
	if cfg.Sandbox.Landlock == "require" && !caps.Landlock {
		return nil, errors.New("sandbox: landlock is required by config but unavailable on this host")
	}
	helper, err := os.Executable()
	if err != nil {
		helper = ""
	}
	policy := sandbox.Policy{
		CommandAllow: cfg.Sandbox.CommandAllowlist,
		EnvAllow:     cfg.Sandbox.EnvAllowlist,
		Landlock:     cfg.Sandbox.Landlock,
	}
	return sandbox.NewProcessRunner(policy, sandbox.Options{
		HelperPath:     helper,
		MaxOutputBytes: cfg.Sandbox.MaxOutputBytes,
		GracePeriod:    2 * time.Second,
		DefaultTimeout: cfg.Sandbox.MaxTimeout,
	}), nil
}

func buildProvider(cfg *config.Config) (provider.Provider, error) {
	if strings.TrimSpace(cfg.Provider.BaseURL) == "" {
		return nil, nil
	}
	switch cfg.Provider.Type {
	case "", "openai":
	default:
		return nil, fmt.Errorf("provider: unsupported type %q", cfg.Provider.Type)
	}
	key := ""
	switch cfg.Provider.APIKey.Source {
	case "", "env":
		if cfg.Provider.APIKey.Env != "" {
			key = os.Getenv(cfg.Provider.APIKey.Env)
			if key == "" {
				return nil, fmt.Errorf("provider: environment variable %s is empty", cfg.Provider.APIKey.Env)
			}
		}
	case "vault":
		return nil, fmt.Errorf("provider: vault api keys are not wired yet")
	}
	client, err := openai.New(openai.Config{
		BaseURL:        cfg.Provider.BaseURL,
		APIKey:         key,
		Timeout:        cfg.Provider.Timeout,
		MaxRetries:     cfg.Provider.MaxRetries,
		DisableRetries: cfg.Provider.MaxRetries == 0,
		BackoffBase:    cfg.Provider.RetryBackoff,
		BackoffMax:     cfg.Provider.RetryMaxBackoff,
	})
	if err != nil {
		return nil, fmt.Errorf("provider: %w", err)
	}
	return client, nil
}

func isLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func runOnce(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	workspace := fs.String("workspace", ".", "workspace directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	_ = workspace
	return errs.ErrNotImplemented
}

func runReplay(args []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	sessionID := fs.String("session", "", "session id")
	out := fs.String("out", "", "output transcript path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	_, _ = sessionID, out
	return errs.ErrNotImplemented
}

func runDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to config.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	dataDir := config.ExpandHome(cfg.DataDir)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("doctor: data dir: %w", err)
	}
	f, err := os.CreateTemp(dataDir, ".doctor-*")
	if err != nil {
		return fmt.Errorf("doctor: data dir is not writable: %w", err)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)

	caps := sandbox.DetectCapabilities()
	pathLabel := *cfgPath
	if pathLabel == "" {
		pathLabel = "(defaults)"
	}
	fmt.Printf("config:        ok (%s)\n", pathLabel)
	fmt.Printf("listen:        %s\n", cfg.Listen)
	fmt.Printf("data_dir:      %s (writable)\n", dataDir)
	fmt.Printf("workspace:     %s\n", cfg.WorkspaceRoot)
	fmt.Printf("provider:      type=%s base_url=%q model=%q\n", cfg.Provider.Type, cfg.Provider.BaseURL, cfg.Provider.Model)
	fmt.Printf("sandbox:       enabled=%t %s\n", cfg.Sandbox.Enabled, caps)
	fmt.Printf("allowlist:     %v\n", cfg.Sandbox.CommandAllowlist)
	if cfg.Sandbox.Enabled && len(cfg.Sandbox.CommandAllowlist) == 0 {
		fmt.Println("warning:       run_command is disabled (empty command allowlist)")
	}
	if cfg.Sandbox.Landlock == "auto" && !caps.Landlock {
		fmt.Println("warning:       landlock requested but unavailable; continuing without it")
	}
	if cfg.Sandbox.Landlock == "require" && !caps.Landlock {
		return errors.New("doctor: sandbox.landlock=require but landlock is unavailable")
	}
	return nil
}
