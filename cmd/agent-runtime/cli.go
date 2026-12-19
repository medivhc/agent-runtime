package main

// Subcommand implementations for the product CLI: one-shot run, transcript
// replay and environment diagnostics. `serve` lives in main.go.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/medivhc/agent-runtime/internal/audit"
	"github.com/medivhc/agent-runtime/internal/auth"
	"github.com/medivhc/agent-runtime/internal/clock"
	"github.com/medivhc/agent-runtime/internal/config"
	"github.com/medivhc/agent-runtime/internal/domain"
	"github.com/medivhc/agent-runtime/internal/engine"
	"github.com/medivhc/agent-runtime/internal/id"
	"github.com/medivhc/agent-runtime/internal/sandbox"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/store"
	"github.com/medivhc/agent-runtime/internal/tools"
)

// runOnce runs a single task in a workspace, waits for the turn to finish and
// prints the final assistant message. It is the offline/scriptable counterpart
// of `serve`.
func runOnce(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to config.json")
	workspace := fs.String("workspace", ".", "workspace directory")
	model := fs.String("model", "", "model name (default: provider.model, else demo-model)")
	providerType := fs.String("provider", "", "provider type override")
	title := fs.String("title", "", "session title")
	timeout := fs.Duration("timeout", 10*time.Minute, "overall timeout")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "usage: agent-runtime run [flags] <task...>\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	task := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if task == "" {
		fs.Usage()
		return errors.New("run: missing task; pass the prompt as positional arguments")
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	ws, err := filepath.Abs(config.ExpandHome(*workspace))
	if err != nil {
		return fmt.Errorf("run: resolve workspace: %w", err)
	}
	if err := os.MkdirAll(ws, 0o700); err != nil {
		return fmt.Errorf("run: workspace %q: %w", ws, err)
	}
	info, err := os.Stat(ws)
	if err != nil {
		return fmt.Errorf("run: workspace %q: %w", ws, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("run: workspace %q is not a directory", ws)
	}

	provType := strings.TrimSpace(*providerType)
	if provType == "" {
		provType = cfg.Provider.Type
	}
	if provType == "" {
		provType = "openai"
	}
	modelName := strings.TrimSpace(*model)
	if modelName == "" {
		modelName = strings.TrimSpace(cfg.Provider.Model)
	}
	if modelName == "" {
		modelName = "demo-model"
	}

	vault, err := buildVault(cfg)
	if err != nil {
		if cfg.Provider.APIKey.Source == "vault" {
			return fmt.Errorf("run: %w", err)
		}
		fmt.Fprintf(os.Stderr, "agent-runtime: warning: %v; credential tools will fail closed\n", err)
		vault = nil
	}
	prov, err := buildProvider(cfg, vault)
	if err != nil {
		return err
	}
	if prov == nil {
		return errors.New("run: no provider configured; set provider.base_url (and an API key) or use `agent-runtime serve` for recovery-only mode")
	}

	dataDir := config.ExpandHome(cfg.DataDir)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("run: create data dir: %w", err)
	}
	st, err := store.Open(context.Background(), filepath.Join(dataDir, "agent.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(context.Background()); err != nil {
		return err
	}

	ids := id.New()
	clk := clock.System{}
	repo := session.NewSQLRepository(st, ids, clk)
	sessions := session.NewManager(repo, ids, clk)
	logger := audit.NewLogger(st, tools.BasicRedactor{})
	broker := buildBroker(cfg, st, logger, clk, vault)

	registry := tools.NewRegistry(tools.NewJSONSchemaValidator())
	if err := tools.RegisterFileTools(registry, tools.FileToolOptions{
		MaxFileBytes: cfg.Sandbox.MaxFileBytes,
	}); err != nil {
		return fmt.Errorf("run: register tools: %w", err)
	}
	if err := tools.RegisterHTTPTool(registry, tools.HTTPToolOptions{}); err != nil {
		return fmt.Errorf("run: register http_request: %w", err)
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
			return fmt.Errorf("run: register run_command: %w", err)
		}
	}
	cleanupMCP, err := registerMCPTools(context.Background(), cfg, registry, newProviderSamplingHandler(prov, modelName))
	if err != nil {
		return fmt.Errorf("run: %w", err)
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	go func() {
		if err := eng.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "agent-runtime: engine:", err)
		}
	}()
	defer func() { _ = eng.Close(context.Background()) }()

	sess, err := sessions.Create(ctx, session.CreateOptions{
		Title:     *title,
		Provider:  provType,
		Model:     modelName,
		Workspace: ws,
		Metadata:  map[string]any{"source": "cli.run"},
	})
	if err != nil {
		return err
	}
	res, err := eng.Submit(ctx, sess.ID, task, engine.SubmitOptions{})
	if err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "session: %s\nturn:    %s (running)\n\n", sess.ID, res.TurnID)

	turn, err := waitTurn(ctx, sessions, sess.ID, res.TurnID)
	if err != nil {
		return err
	}
	msgs, err := sessions.Messages(ctx, sess.ID, 0, 0)
	if err != nil {
		return err
	}
	// Print the final assistant answer, not intermediate "let me call a tool"
	// narration from earlier model steps.
	final := ""
	for _, m := range msgs {
		if m.Role == domain.RoleAssistant && strings.TrimSpace(m.Content) != "" {
			final = strings.TrimSpace(m.Content)
		}
	}
	if final != "" {
		fmt.Println(final)
	}

	switch turn.Status {
	case session.TurnCompleted:
		return nil
	case session.TurnCancelled:
		return fmt.Errorf("run: turn cancelled")
	case session.TurnInterrupted:
		return fmt.Errorf("run: turn interrupted (process restart); resubmit to continue")
	default:
		if turn.ErrorCode != "" || turn.ErrorMsg != "" {
			return fmt.Errorf("run: turn %s: %s %s", turn.Status, turn.ErrorCode, turn.ErrorMsg)
		}
		return fmt.Errorf("run: turn finished with status %s", turn.Status)
	}
}

// waitTurn polls until the turn reaches a terminal status.
func waitTurn(ctx context.Context, sessions *session.Manager, sessionID, turnID string) (*session.Turn, error) {
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		turns, err := sessions.ListTurns(ctx, sessionID, 0, 0)
		if err != nil {
			return nil, err
		}
		for _, t := range turns {
			if t.ID != turnID {
				continue
			}
			switch t.Status {
			case session.TurnCompleted, session.TurnFailed, session.TurnCancelled, session.TurnInterrupted:
				return t, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("run: waiting for turn: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

// replayTranscript is the serialized form written by `agent-runtime replay`.
type replayTranscript struct {
	Session  sessionHeader   `json:"session"`
	Turns    []turnRecord    `json:"turns"`
	Messages []messageRecord `json:"messages"`
}

type sessionHeader struct {
	ID        string `json:"id"`
	Title     string `json:"title,omitempty"`
	Status    string `json:"status"`
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	Workspace string `json:"workspace"`
	CreatedAt string `json:"created_at"`
}

type turnRecord struct {
	ID         string `json:"id"`
	Seq        int64  `json:"seq"`
	Status     string `json:"status"`
	Input      string `json:"input"`
	ErrorCode  string `json:"error_code,omitempty"`
	Finish     string `json:"finish_reason,omitempty"`
	QueuedAt   string `json:"queued_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
}

type messageRecord struct {
	Seq        int64             `json:"seq"`
	Role       string            `json:"role"`
	Content    string            `json:"content,omitempty"`
	Name       string            `json:"name,omitempty"`
	ToolCallID string            `json:"tool_call_id,omitempty"`
	ToolCalls  []domain.ToolCall `json:"tool_calls,omitempty"`
}

// runReplay prints or writes a stored session transcript. With no session ID it
// lists the sessions available in the data directory.
func runReplay(args []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to config.json")
	sessionID := fs.String("session", "", "session id to replay")
	out := fs.String("out", "", "write the transcript here instead of stdout")
	format := fs.String("format", "text", "output format: text|json")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "usage: agent-runtime replay [flags]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *format != "text" && *format != "json" {
		return fmt.Errorf("replay: unknown --format %q (want text or json)", *format)
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	dataDir := config.ExpandHome(cfg.DataDir)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("replay: create data dir: %w", err)
	}
	st, err := store.Open(context.Background(), filepath.Join(dataDir, "agent.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(context.Background()); err != nil {
		return err
	}

	ctx := context.Background()
	if strings.TrimSpace(*sessionID) == "" {
		return listSessions(ctx, st)
	}

	row, err := st.GetSession(ctx, *sessionID)
	if err != nil {
		return fmt.Errorf("replay: session %q: %w", *sessionID, err)
	}
	turns, err := st.ListTurns(ctx, *sessionID, 0, 0)
	if err != nil {
		return err
	}
	msgs, err := st.ListMessages(ctx, *sessionID, 0, 0)
	if err != nil {
		return err
	}

	tr := replayTranscript{Session: sessionHeader{
		ID: row.ID, Title: row.Title, Status: row.Status, Provider: row.Provider,
		Model: row.Model, Workspace: row.Workspace, CreatedAt: row.CreatedAt,
	}}
	for _, t := range turns {
		rec := turnRecord{
			ID: t.ID, Seq: t.Seq, Status: t.Status, Input: t.Input, QueuedAt: t.QueuedAt,
		}
		if t.ErrorCode != nil {
			rec.ErrorCode = *t.ErrorCode
		}
		if t.FinishReason != nil {
			rec.Finish = *t.FinishReason
		}
		if t.FinishedAt != nil {
			rec.FinishedAt = *t.FinishedAt
		}
		tr.Turns = append(tr.Turns, rec)
	}
	for _, m := range msgs {
		rec := messageRecord{
			Seq: m.Seq, Role: m.Role, Content: m.Content, Name: m.Name,
			ToolCallID: m.ToolCallID,
		}
		if strings.TrimSpace(m.ToolCallsJSON) != "" {
			var calls []domain.ToolCall
			if err := json.Unmarshal([]byte(m.ToolCallsJSON), &calls); err == nil {
				rec.ToolCalls = calls
			}
		}
		tr.Messages = append(tr.Messages, rec)
	}

	if *out != "" {
		data, err := json.MarshalIndent(tr, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(config.ExpandHome(*out), append(data, '\n'), 0o600); err != nil {
			return fmt.Errorf("replay: write %q: %w", *out, err)
		}
		fmt.Fprintf(os.Stderr, "replay: wrote %s (%d turns, %d messages)\n",
			*out, len(tr.Turns), len(tr.Messages))
		return nil
	}

	if *format == "json" {
		data, err := json.MarshalIndent(tr, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(data))
		return nil
	}
	printTranscript(tr)
	return nil
}

func listSessions(ctx context.Context, st *store.Store) error {
	rows, err := st.ListSessions(ctx, "", 0)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		fmt.Println("no sessions stored; create one with `agent-runtime run ...` or POST /v1/sessions")
		return nil
	}
	fmt.Printf("%-28s %-10s %-18s %s\n", "ID", "STATUS", "MODEL", "TITLE")
	for _, r := range rows {
		fmt.Printf("%-28s %-10s %-18s %s\n", r.ID, r.Status, r.Model, r.Title)
	}
	fmt.Println("\nreplay one with: agent-runtime replay -session <id>")
	return nil
}

func printTranscript(tr replayTranscript) {
	s := tr.Session
	fmt.Printf("session %s  status=%s  model=%s\n", s.ID, s.Status, s.Model)
	if s.Title != "" {
		fmt.Printf("title: %s\n", s.Title)
	}
	fmt.Printf("workspace: %s\n\n", s.Workspace)

	if len(tr.Turns) > 0 {
		fmt.Println("--- turns ---")
		for _, t := range tr.Turns {
			line := fmt.Sprintf("#%d %s  %s", t.Seq, t.ID, t.Status)
			if t.ErrorCode != "" {
				line += "  error=" + t.ErrorCode
			}
			fmt.Println(line)
		}
		fmt.Println()
	}

	fmt.Println("--- messages ---")
	for _, m := range tr.Messages {
		header := fmt.Sprintf("#%d %-9s", m.Seq, m.Role)
		if m.Name != "" {
			header += " " + m.Name
		}
		if m.ToolCallID != "" {
			header += " (" + m.ToolCallID + ")"
		}
		if m.Content != "" {
			fmt.Printf("%s %s\n", header, oneLine(m.Content))
		} else {
			fmt.Println(header)
		}
		for _, call := range m.ToolCalls {
			fmt.Printf("    -> tool %s %s\n", call.Name, string(call.Arguments))
		}
	}
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// runDoctor validates the runtime environment: config, data directory, SQLite
// schema, API token, workspace root, provider and sandbox settings. It is the
// "does my machine work" companion to `serve`.
func runDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to config.json")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "usage: agent-runtime doctor [flags]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Printf("[fail] config: %v\n", err)
		return err
	}
	fmt.Println("[ok]   config loaded")

	failed := false
	check := func(ok bool, label string, detail string) {
		state := "[ok]  "
		if !ok {
			state = "[fail]"
			failed = true
		}
		if detail != "" {
			fmt.Printf("%s %s: %s\n", state, label, detail)
		} else {
			fmt.Printf("%s %s\n", state, label)
		}
	}
	warn := func(label, detail string) { fmt.Printf("[warn] %s: %s\n", label, detail) }
	info := func(label, detail string) { fmt.Printf("[info] %s: %s\n", label, detail) }

	dataDir := config.ExpandHome(cfg.DataDir)
	if err := os.MkdirAll(dataDir, 0o700); err == nil {
		check(true, "data_dir", dataDir)
	} else {
		check(false, "data_dir", err.Error())
	}

	ctx := context.Background()
	var st *store.Store
	if !failed {
		st, err = store.Open(ctx, filepath.Join(dataDir, "agent.db"))
		if err != nil {
			check(false, "database", err.Error())
		} else {
			defer st.Close()
			if err := st.Migrate(ctx); err != nil {
				check(false, "database schema", err.Error())
			} else if v, err := st.SchemaVersion(ctx); err != nil {
				check(false, "database schema", err.Error())
			} else {
				check(true, "database", fmt.Sprintf("sqlite ok, schema v%d", v))
			}
		}
	}

	if !failed {
		if _, err := config.EnsureAPIToken(dataDir); err != nil {
			check(false, "api token", err.Error())
		} else if mgr, err := auth.Load(config.TokenPath(dataDir)); err != nil {
			check(false, "api token", err.Error())
		} else {
			check(true, "api token", fmt.Sprintf("%s (%d token(s), %d client(s))",
				config.TokenPath(dataDir), len(mgr.Credentials()), len(mgr.ClientIDs())))
		}
	}

	wsRoot := config.ExpandHome(cfg.WorkspaceRoot)
	if err := os.MkdirAll(wsRoot, 0o700); err == nil {
		check(true, "workspace_root", wsRoot)
	} else {
		check(false, "workspace_root", err.Error())
	}

	// Provider: optional for recovery-only mode, fatal for real turns.
	if strings.TrimSpace(cfg.Provider.BaseURL) == "" {
		warn("provider", "not configured; serve runs recovery-only and `run` will refuse to start")
	} else {
		keyOK := true
		switch cfg.Provider.APIKey.Source {
		case "", "env":
			if cfg.Provider.APIKey.Env == "" {
				warn("provider.api_key", "no env var configured; requests will be sent without a key")
			} else if os.Getenv(cfg.Provider.APIKey.Env) == "" {
				keyOK = false
				warn("provider.api_key", fmt.Sprintf("env %s is empty", cfg.Provider.APIKey.Env))
			}
		case "vault":
			warn("provider.api_key", "vault-backed keys are not wired yet")
		}
		if keyOK {
			check(true, "provider", fmt.Sprintf("%s %s", cfg.Provider.Type, cfg.Provider.BaseURL))
		}
	}

	if cfg.Sandbox.Enabled {
		caps := sandbox.DetectCapabilities()
		info("sandbox", fmt.Sprintf("enabled; landlock=%s available=%t timeout=%s",
			cfg.Sandbox.Landlock, caps.Landlock, cfg.Sandbox.MaxTimeout))
		if cfg.Sandbox.Landlock == "require" && !caps.Landlock {
			check(false, "sandbox.landlock", "require requested but unavailable on this host")
		}
		if cfg.Sandbox.Landlock == "auto" && !caps.Landlock {
			warn("sandbox.landlock", "auto requested but unavailable; continuing without it")
		}
		if len(cfg.Sandbox.CommandAllowlist) == 0 {
			warn("sandbox.command_allowlist", "empty; run_command is disabled and only file tools are available")
		} else {
			info("sandbox.command_allowlist", strings.Join(cfg.Sandbox.CommandAllowlist, ", "))
		}
	} else {
		warn("sandbox", "disabled; tools run without process isolation")
	}

	if len(cfg.Credentials) > 0 {
		names := make([]string, 0, len(cfg.Credentials))
		for name := range cfg.Credentials {
			names = append(names, name)
		}
		sort.Strings(names)
		info("credentials", fmt.Sprintf("%d configured: %s", len(names), strings.Join(names, ", ")))
		if strings.EqualFold(strings.TrimSpace(cfg.Vault.Type), "") || strings.EqualFold(strings.TrimSpace(cfg.Vault.Type), "nexus") {
			home := config.ExpandHome(cfg.Vault.NexusHome)
			if _, err := os.Stat(home); err != nil {
				warn("vault", fmt.Sprintf("nexus home %s not found (%v)", home, err))
			} else {
				check(true, "vault", home)
				vault, err := buildVault(cfg)
				if err != nil {
					warn("vault", err.Error())
				} else if secretNames, err := vault.ListSecrets(ctx); err != nil {
					warn("vault", fmt.Sprintf("nexus ListSecrets failed: %v", err))
				} else {
					info("vault", fmt.Sprintf("nexus reachable; %d secret name(s) visible", len(secretNames)))
				}
			}
		}
	}

	fmt.Println()
	if failed {
		return errors.New("doctor: one or more required checks failed")
	}
	fmt.Println("doctor: all required checks passed")
	return nil
}

// runToken manages the loopback API token file. Tokens are never printed by
// `list`; add/rotate print the new token exactly once so it can be handed to a
// client. Rotation keeps one previous token valid by default for zero-downtime
// client cutover.
func runToken(args []string) error {
	fs := flag.NewFlagSet("token", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to config.json")
	dataDir := fs.String("data-dir", "", "data directory (default: config data_dir)")
	clientID := fs.String("client", "default", "client id")
	keep := fs.Int("keep", 2, "rotate: number of tokens to keep valid (including the new one)")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `usage: agent-runtime token [flags] <list|add|rotate|remove>

  list     list client ids and token fingerprints (never tokens)
  add      generate and print a token for -client
  rotate   replace the current token for -client, keeping -keep tokens valid
  remove   remove every token for -client

`)
		fs.PrintDefaults()
	}
	// Accept both `token list -client x` and `token -client x list`. Go's flag
	// package stops at the first positional argument, so peel off a leading
	// action before parsing flags.
	action := ""
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action = args[0]
		rest = args[1:]
	}
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if action == "" && fs.NArg() > 0 {
		action = fs.Arg(0)
	}
	if fs.NArg() > 1 || (fs.NArg() == 1 && action != fs.Arg(0)) {
		fs.Usage()
		return fmt.Errorf("token: unexpected arguments %v", fs.Args())
	}
	if action == "" {
		fs.Usage()
		return errors.New("token: missing action")
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	dir := config.ExpandHome(cfg.DataDir)
	if strings.TrimSpace(*dataDir) != "" {
		dir = config.ExpandHome(*dataDir)
	}
	if _, err := config.EnsureAPIToken(dir); err != nil {
		return err
	}
	path := config.TokenPath(dir)

	switch action {
	case "list":
		mgr, err := auth.Load(path)
		if err != nil {
			return err
		}
		fmt.Printf("token file: %s\n", path)
		for _, c := range mgr.Credentials() {
			marker := ""
			if c.ClientID == auth.DefaultClientID {
				marker = " (default)"
			}
			fmt.Printf("  %-24s %s%s\n", c.ClientID, c.Fingerprint(), marker)
		}
	case "add":
		cred, err := auth.Add(path, *clientID)
		if err != nil {
			return err
		}
		fmt.Println(cred.Token)
	case "rotate":
		cred, err := auth.Rotate(path, *clientID, *keep)
		if err != nil {
			return err
		}
		fmt.Println(cred.Token)
	case "remove":
		n, err := auth.Remove(path, *clientID)
		if err != nil {
			return err
		}
		fmt.Printf("removed %d token(s) for client %q\n", n, *clientID)
	default:
		fs.Usage()
		return fmt.Errorf("token: unknown action %q", action)
	}
	return nil
}
