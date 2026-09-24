package main

import (
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"agentmate/internal/hook"
	"agentmate/internal/httpapi"
	"agentmate/internal/install"
	"agentmate/internal/service"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "hook":
			runHook(os.Args[2:])
			return
		case "configure-hooks":
			runConfigureHooks()
			return
		case "daemon":
			runDaemon(os.Args[2:])
			return
		}
	}
	runDaemon(os.Args[1:])
}

func runDaemon(args []string) {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:8765", "listen address")
	timeout := fs.Duration("session-timeout", 5*time.Minute, "session inactivity timeout")
	_ = fs.Parse(args)
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	manager := service.NewManager(*timeout, logger)
	stop := make(chan struct{})
	defer close(stop)
	go manager.RunExpiry(stop, 30*time.Second)
	logger.Info("agentmate daemon starting", "listen", *listen, "session_timeout", timeout.String())
	if err := http.ListenAndServe(*listen, httpapi.New(manager, logger)); err != nil {
		logger.Error("daemon stopped", "error", err)
		os.Exit(1)
	}
}

func runHook(args []string) {
	fs := flag.NewFlagSet("hook", flag.ContinueOnError)
	provider := fs.String("provider", "", "agent provider")
	endpoint := fs.String("endpoint", hook.EndpointFromEnv(), "event endpoint")
	if err := fs.Parse(args); err != nil {
		return
	}
	if *provider == "" {
		fmt.Fprintln(os.Stderr, "agentmate hook: --provider is required")
		return
	}
	if err := hook.Run(*provider, *endpoint, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "agentmate hook:", err)
	}
}

func runConfigureHooks() {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := install.ConfigureHooks(home, install.LookPath, "/usr/local/bin/agentmate"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("AgentMate hooks configured. Review and trust Codex hooks with /hooks if prompted.")
}
