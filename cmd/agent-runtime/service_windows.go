//go:build windows

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"
)

const defaultServiceName = "agent-runtime"

// runService implements Windows service management through the Service
// Control Manager (the same API sc.exe uses):
//
//	agent-runtime service install -config C:\agent\config.json
//	agent-runtime service start
//	agent-runtime service status
//	agent-runtime service stop
//	agent-runtime service uninstall
//
// `service run` is the entry point the SCM invokes; users do not run it
// directly.
func runService(args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		serviceUsage()
		if len(args) == 0 {
			return errors.New("service: missing action")
		}
		return nil
	}
	action := args[0]
	fs := flag.NewFlagSet("service "+action, flag.ContinueOnError)
	name := fs.String("name", defaultServiceName, "Windows service name")
	cfgPath := fs.String("config", "", "absolute path to config.json (recommended for SCM)")
	fs.Usage = serviceUsage
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("service: unexpected arguments %v", fs.Args())
	}

	switch action {
	case "install":
		return installWindowsService(*name, *cfgPath)
	case "uninstall":
		return removeWindowsService(*name)
	case "start":
		return controlWindowsService(*name, "start")
	case "stop":
		return controlWindowsService(*name, "stop")
	case "status":
		return statusWindowsService(*name)
	case "run":
		return runWindowsService(*name, *cfgPath)
	default:
		serviceUsage()
		return fmt.Errorf("service: unknown action %q", action)
	}
}

func serviceUsage() {
	fmt.Fprint(os.Stderr, `usage: agent-runtime service <install|uninstall|start|stop|status|run> [flags]

  install    register the service (starts at boot, runs as LocalSystem)
  uninstall  stop and remove the service
  start      ask the SCM to start the service
  stop       ask the SCM to stop the service
  status     print the current SCM state
  run        SCM entry point; do not run directly

flags: -name <service-name> -config <absolute-config-path>
`)
}

func installWindowsService(name, cfgPath string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("service install: locate executable: %w", err)
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return fmt.Errorf("service install: resolve executable: %w", err)
	}
	if cfgPath != "" {
		cfgPath, err = filepath.Abs(cfgPath)
		if err != nil {
			return fmt.Errorf("service install: resolve config: %w", err)
		}
	}

	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("service install: connect to SCM: %w", err)
	}
	defer m.Disconnect()

	if existing, err := m.OpenService(name); err == nil {
		_ = existing.Close()
		return fmt.Errorf("service install: service %q already exists", name)
	}

	args := []string{"service", "run", "--name", name}
	if cfgPath != "" {
		args = append(args, "--config", cfgPath)
	}
	s, err := m.CreateService(name, exe, mgr.Config{
		DisplayName: "agent-runtime",
		Description: "Personal agent execution engine (loopback HTTP API).",
		StartType:   mgr.StartAutomatic,
	}, args...)
	if err != nil {
		return fmt.Errorf("service install: create service: %w", err)
	}
	defer s.Close()

	// Optional: register an event log source so `service run` can report
	// startup and serve errors to the Windows Event Viewer. A missing source
	// is not fatal; logs then fall back to stderr/none.
	if err := eventlog.InstallAsEventCreate(name, eventlog.Error|eventlog.Warning|eventlog.Info); err != nil {
		fmt.Printf("warning: register event log source: %v\n", err)
	}

	fmt.Printf("installed service %q -> %s\n", name, exe)
	if cfgPath != "" {
		fmt.Printf("config: %s\n", cfgPath)
	}
	fmt.Printf("start it with: agent-runtime service start -name %s\n", name)
	return nil
}

func removeWindowsService(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("service uninstall: connect to SCM: %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(name)
	if err != nil {
		return fmt.Errorf("service uninstall: open %q: %w", name, err)
	}
	defer s.Close()
	if _, err := s.Control(svc.Stop); err == nil {
		// Give the handler a moment to report StopPending/Stopped.
		for i := 0; i < 20; i++ {
			st, qerr := s.Query()
			if qerr != nil || st.State == svc.Stopped {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	if err := s.Delete(); err != nil {
		return fmt.Errorf("service uninstall: delete %q: %w", name, err)
	}
	_ = eventlog.Remove(name)
	fmt.Printf("removed service %q\n", name)
	return nil
}

func controlWindowsService(name, action string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("service %s: connect to SCM: %w", action, err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return fmt.Errorf("service %s: open %q: %w", action, name, err)
	}
	defer s.Close()

	switch action {
	case "start":
		if err := s.Start(); err != nil {
			return fmt.Errorf("service start: %w", err)
		}
		fmt.Printf("started service %q\n", name)
	case "stop":
		if _, err := s.Control(svc.Stop); err != nil {
			return fmt.Errorf("service stop: %w", err)
		}
		fmt.Printf("stop requested for service %q\n", name)
	}
	return nil
}

func statusWindowsService(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("service status: connect to SCM: %w", err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return fmt.Errorf("service status: open %q: %w", name, err)
	}
	defer s.Close()
	st, err := s.Query()
	if err != nil {
		return fmt.Errorf("service status: query %q: %w", name, err)
	}
	fmt.Printf("service %q: state=%d pid=%d\n", name, st.State, st.ProcessId)
	return nil
}

func runWindowsService(name, cfgPath string) error {
	isService, err := svc.IsWindowsService()
	if err != nil {
		return fmt.Errorf("service run: %w", err)
	}
	if !isService {
		return errors.New("service run: start this through the Windows Service Control Manager")
	}
	var logger *eventlog.Log
	if l, err := eventlog.Open(name); err == nil {
		logger = l
		defer logger.Close()
	}
	args := []string(nil)
	if cfgPath != "" {
		args = []string{"--config", cfgPath}
	}
	h := &windowsServiceHandler{serveArgs: args, log: logger}
	if err := svc.Run(name, h); err != nil {
		h.logError("service exited with error: %v", err)
		return err
	}
	return nil
}

type windowsServiceHandler struct {
	serveArgs []string
	log       *eventlog.Log
}

func (h *windowsServiceHandler) logError(format string, args ...any) {
	if h.log != nil {
		_ = h.log.Error(1, fmt.Sprintf(format, args...))
	}
}

func (h *windowsServiceHandler) logInfo(format string, args ...any) {
	if h.log != nil {
		_ = h.log.Info(1, fmt.Sprintf(format, args...))
	}
}

func (h *windowsServiceHandler) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- serveWithContext(ctx, h.serveArgs) }()

	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	h.logInfo("agent-runtime service started")
	for {
		select {
		case err := <-errCh:
			if err != nil && !errors.Is(err, context.Canceled) {
				h.logError("serve stopped unexpectedly: %v", err)
				return false, 1
			}
			h.logInfo("agent-runtime service stopped")
			return false, 0
		case req := <-requests:
			switch req.Cmd {
			case svc.Interrogate:
				status <- req.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				select {
				case <-errCh:
				case <-time.After(10 * time.Second):
					h.logError("serve did not stop within 10s; exiting anyway")
				}
				h.logInfo("agent-runtime service stopped")
				return false, 0
			}
		}
	}
}
