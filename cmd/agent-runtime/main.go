// Command agent-runtime is the single-binary personal agent execution engine.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/medivhc/agent-runtime/internal/config"
	"github.com/medivhc/agent-runtime/internal/errs"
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
	if err := fs.Parse(args); err != nil {
		return err
	}
	if _, err := config.Load(*cfgPath); err != nil {
		return err
	}
	return errs.ErrNotImplemented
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
	_ = cfgPath
	return errs.ErrNotImplemented
}
