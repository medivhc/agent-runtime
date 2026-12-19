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
	"github.com/medivhc/agent-runtime/internal/auth"
	"github.com/medivhc/agent-runtime/internal/buildinfo"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/config"
	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/engine"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/provider"
	"github.com/medivhc/agent-runtime/internal/provider/openai"
	"github.com/medivhc/agent-runtime/internal/sandbox"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/store"
	"github.com/medivhc/agent-runtime/internal/tools"
	"github.com/medivhc/agent-runtime/internal/tracing"
)

func main() {
	os.Exit(exitCode(run(os.Args[1:])))
}

// exitCode is the process exit-status contract: 0 for handled success, 1 for
// any error returned by run. An explicit help request (`serve -h`,
// `run --help`, ...) surfaces as flag.ErrHelp after the subcommand has already
// printed its usage; it is a request, not a failure, so it exits 0 without the
// "agent-runtime:" error line. Every other error is printed exactly once,
// prefixed with "agent-runtime:", so scripts and service managers can treat
// every non-zero status the same way while still matching the reported cause.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	fmt.Fprintln(os.Stderr, "agent-runtime:", err)
	return 1
}

func run(args []string) error {
	return runWithContext(context.Background(), args)
}

// runWithContext is run with a caller-supplied root context. The CLI uses a
// background context; tests pass a cancelable context to exercise the same
// graceful shutdown path as a signal or SCM stop.
func runWithContext(parent context.Context, args []string) error {
	if len(args) == 0 {
		usage()
		return nil
	}

	switch args[0] {
	case "serve", "run", "replay", "doctor", "token", "service", "gc":
		started := time.Now()
		if err := tracing.Init(tracing.FromEnv()); err != nil {
			return err
		}
		defer func() {
			tracing.Event(context.Background(), tracing.LevelInfo, "process.stop",
				tracing.Str("command", args[0]),
				tracing.Str("version", buildinfo.Version),
				tracing.Str("commit", buildinfo.Commit),
				tracing.Dur("dur", time.Since(started)),
			)
			_ = tracing.Close()
		}()
		tracing.Event(context.Background(), tracing.LevelInfo, "process.start",
			tracing.Str("command", args[0]),
			tracing.Str("version", buildinfo.Version),
			tracing.Str("commit", buildinfo.Commit),
		)
	}

	switch args[0] {
	case "serve":
		return serveWithContext(parent, args[1:])
	case "service":
		return runService(args[1:])
	case "run":
		return runOnce(args[1:])
	case "replay":
		return runReplay(args[1:])
	case "doctor":
		return runDoctor(args[1:])
	case "token":
		return runToken(args[1:])
	case "gc":
		return runGC(args[1:])
	case "__sandbox-exec":
		return sandbox.RunHelperFromArgs(args[1:])
	case "version", "-version", "--version":
		fmt.Println(buildinfo.String())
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
	fmt.Fprint(os.Stderr, `usage: agent-runtime <serve|run|replay|doctor|token|service|gc|version> [flags]

  serve    run the HTTP API and engine
  run      run one task in a workspace
  replay   replay a stored session transcript
  doctor   check database, vault and sandbox capabilities
  token    list, add, rotate or remove API tokens
  service  install/uninstall/run as a Windows service
  gc       remove expired idempotency keys and optionally old inactive sessions
`)
}

// serveWithContext runs the HTTP API until ctx is cancelled. The Windows
// service handler supplies a context it can cancel on SCM stop/shutdown.
func serveWithContext(parent context.Context, args []string) error {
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

	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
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
	if _, err := config.EnsureAPIToken(dataDir); err != nil {
		return err
	}
	tokens, err := auth.Load(config.TokenPath(dataDir))
	if err != nil {
		return err
	}

	ids := id.New()
	clk := clock.System{}
	repo := session.NewSQLRepository(st, ids, clk)
	sessions := session.NewManager(repo, ids, clk)
	logger := audit.NewLogger(st, tools.BasicRedactor{})

	vault, err := buildVault(cfg)
	if err != nil {
		if cfg.Provider.APIKey.Source == "vault" {
			return fmt.Errorf("serve: %w", err)
		}
		fmt.Fprintf(os.Stderr, "agent-runtime: warning: %v; credential tools will fail closed\n", err)
		vault = nil
	}
	prov, err := buildProvider(cfg, vault)
	if err != nil {
		return err
	}
	broker := buildBroker(cfg, st, logger, clk, vault)
	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if err := tools.RegisterFileTools(registry, tools.FileToolOptions{
		MaxFileBytes: cfg.Sandbox.MaxFileBytes,
	}); err != nil {
		return fmt.Errorf("serve: register tools: %w", err)
	}
	if err := tools.RegisterHTTPTool(registry, tools.HTTPToolOptions{}); err != nil {
		return fmt.Errorf("serve: register http_request: %w", err)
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
	cleanupMCP, err := registerMCPTools(ctx, cfg, registry, newProviderSamplingHandler(prov, cfg.Provider.Model))
	if err != nil {
		return fmt.Errorf("serve: %w", err)
	}
	defer cleanupMCP()

	eng, err := engine.New(engine.Deps{
		Sessions: sessions,
		Provider: prov,
		Tools:    registry,
		Sandbox:  runner,
		Cred:     broker,
		Audit:    logger,
		Clock:    clk,
		Config: engine.Config{
			MaxTurnsPerSession:             cfg.Limits.MaxTurnsPerSession,
			MaxConcurrentSessions:          cfg.Limits.MaxConcurrentSessions,
			MaxConcurrentSessionsPerClient: cfg.Limits.MaxConcurrentSessionsPerClient,
			MaxContextBytes:                cfg.Limits.MaxContextBytes,
			MaxToolResultBytes:             int(cfg.Limits.MaxToolResultBytes),
			DefaultToolTimeout:             cfg.Sandbox.MaxTimeout,
		},
	})
	if err != nil {
		return err
	}
	schemaVersion, _ := st.SchemaVersion(ctx)

	server := api.New(api.Deps{
		Engine:               eng,
		Sessions:             sessions,
		Audit:                logger,
		Idempotency:          api.NewIdempotencyStore(st),
		Auth:                 tokens,
		MaxRequestsPerClient: cfg.Limits.MaxConcurrentRequestsPerClient,
		MaxBody:              cfg.Limits.MaxRequestBody,
		Version:              buildinfo.Version,
		Commit:               buildinfo.Commit,
		BuildDate:            buildinfo.BuildDate,
		SchemaVersion:        schemaVersion,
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

func buildProvider(cfg *config.Config, vault cred.Vault) (provider.Provider, error) {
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
		secret, err := loadVaultSecret(context.Background(), vault, cfg.Provider.APIKey.VaultSecret)
		if err != nil {
			return nil, fmt.Errorf("provider: load vault api key: %w", err)
		}
		key = secret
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
