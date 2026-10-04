package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"agentmate/internal/device"
	"agentmate/internal/httpapi"
	"agentmate/internal/plainlog"
	"agentmate/internal/proxy"
	"agentmate/internal/remote"
	"agentmate/internal/securestore"
)

type serverFlags []string

func (s *serverFlags) String() string         { return strings.Join(*s, ",") }
func (s *serverFlags) Set(value string) error { *s = append(*s, value); return nil }
func runProxy(args []string) {
	fs := flag.NewFlagSet("proxy", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:8767", "local Web address")
	config := fs.String("config", "", "private proxy configuration file")
	ports := fs.String("device-ports", "", "comma-separated serial ports")
	levelName := fs.String("log-level", "info", "log level")
	background := fs.Bool("background", false, "detach the console for user autostart")
	logFile := fs.String("log-file", "", "private runtime log file")
	var servers serverFlags
	fs.Var(&servers, "server", "HTTPS server origin (repeatable)")
	_ = fs.Parse(args)
	level, err := parseLogLevel(*levelName)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	output := os.Stdout
	if *logFile != "" {
		if err = os.MkdirAll(filepath.Dir(*logFile), 0700); err == nil {
			err = securestore.Protect(filepath.Dir(*logFile), true)
		}
		if err == nil {
			if _, statErr := os.Lstat(*logFile); statErr == nil {
				err = securestore.Check(*logFile)
			} else if !os.IsNotExist(statErr) {
				err = statErr
			}
		}
		if err == nil {
			output, err = os.OpenFile(*logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		}
		if err == nil {
			err = securestore.Protect(*logFile, false)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "agentmate proxy log:", err)
			os.Exit(1)
		}
		defer output.Close()
	}
	if *background {
		detachConsole()
	}
	logger := slog.New(plainlog.New(output, level))
	if err = serveProxy(*listen, *config, *ports, servers, logger); err != nil {
		logger.Error("AgentMate proxy stopped", "error", err)
		os.Exit(1)
	}
}
func serveProxy(address, configPath, portList string, servers []string, logger *slog.Logger) error {
	if configPath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		configPath = filepath.Join(home, ".agentmate", "proxy.json")
	}
	path, err := filepath.Abs(configPath)
	if err != nil {
		return err
	}
	manager, err := proxy.New(path, logger)
	if err != nil {
		return fmt.Errorf("initialize proxy: %w", err)
	}
	if len(servers) > 0 {
		config := manager.View().Config
		selected := false
		configured := config.Servers
		config.Servers = nil
		for _, raw := range servers {
			found := false
			for _, saved := range configured {
				if strings.TrimRight(saved.URL, "/") == strings.TrimRight(raw, "/") {
					config.Servers = append(config.Servers, saved)
					found = true
					if saved.ID == config.Selected {
						selected = true
					}
					break
				}
			}
			if !found {
				parsed, parseErr := url.Parse(raw)
				if parseErr != nil {
					return parseErr
				}
				config.Servers = append(config.Servers, proxy.ServerConfig{ID: remote.RandomID(), Name: parsed.Host, URL: raw})
			}
		}
		if !selected {
			config.Selected = ""
		}
		if err = manager.Update(config); err != nil {
			return err
		}
	}
	var ports []string
	for _, port := range strings.Split(portList, ",") {
		if port = strings.TrimSpace(port); port != "" {
			ports = append(ports, port)
		}
	}
	devices, err := device.New(manager, manager.Usage(), logger, ports)
	if err != nil {
		return fmt.Errorf("initialize proxy devices: %w", err)
	}
	manager.SetDevices(devices)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	managerDone := make(chan struct{})
	go func() {
		defer close(managerDone)
		manager.Run(ctx)
	}()
	defer func() {
		stop()
		select {
		case <-managerDone:
		case <-time.After(3 * time.Second):
		}
	}()
	go devices.Run(ctx)
	server := &http.Server{Addr: address, Handler: httpapi.NewProxy(manager, logger, devices), ReadHeaderTimeout: 10 * time.Second}
	defer server.Close()
	errors := make(chan error, 1)
	go func() { errors <- server.ListenAndServe() }()
	logger.Info("AgentMate proxy starting", "listen", address)
	select {
	case err := <-errors:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return server.Shutdown(shutdown)
	}
}
