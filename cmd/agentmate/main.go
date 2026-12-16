// Command agentmate 是本地守护进程：收集 Codex 与 Claude Code 的生命周期 hook，
// 并在内存里汇总各 agent 会话的当前状态。
//
// 子命令：
//
//	agentmate [daemon] [-listen addr] [-session-timeout duration]
//	agentmate hook --provider codex|claude
//	agentmate configure-hooks [--replace-hooks]
//
// package main 是可执行程序的入口包。Go 规定：只有 main 包里的 main 函数
// 会在程序启动时被调用。其他目录下的 package 都是库，不能单独运行。
package main

import (
	"agentmate/internal/nodeconfig"
	"agentmate/internal/securestore"
	"agentmate/internal/sources"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	// 模块路径来自 go.mod 的 module agentmate。
	// internal/ 前缀是 Go 的可见性约定：这个目录只能被本模块内部 import。
	"agentmate/internal/codexusage"
	"agentmate/internal/device"
	"agentmate/internal/hook"
	"agentmate/internal/httpapi"
	"agentmate/internal/install"
	"agentmate/internal/ipc"
	"agentmate/internal/peripheral"
	"agentmate/internal/plainlog"
	"agentmate/internal/remote"
	"agentmate/internal/service"
	"agentmate/internal/update"
	"agentmate/internal/version"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "-h", "--help", "help":
			printUsage(os.Stdout)
			return
		case "version", "-version", "--version":
			fmt.Println(version.Version)
			return
		}
	}
	// os.Args[0] 是程序自身的路径，os.Args[1] 起才是用户传入的参数。
	// 先判断长度再按下标取值，避免没有参数时越界。
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "update-apply":
			runUpdateApply(os.Args[2:])
			return
		case "hook":
			// 切片表达式 a[2:] 表示从下标 2 到末尾，这里把子命令后面的 flag 切出去。
			runHook(os.Args[2:])
			return
		case "statusline":
			runStatusLine(os.Args[2:])
			return
		case "install":
			runInstall(os.Args[2:])
			return
		case "configure-hooks":
			runConfigureHooks(os.Args[2:])
			return
		case "configure-service":
			runConfigureService(os.Args[2:])
			return
		case "daemon":
			runDaemon(os.Args[2:])
			return
		}
	}
	// 没写子命令，或第一个参数是 -listen 这类 flag 时，按 daemon 启动。
	// 没有任何额外参数时 os.Args[1:] 是空切片，不会越界。
	runDaemon(os.Args[1:])
}

func printUsage(output *os.File) {
	fmt.Fprintln(output, `AgentMate — local hooks, remote sources and USB devices
Usage: agentmate [daemon] [options]
       agentmate install [--skip-hooks] [--providers codex,claude,agy] [--replace-hooks]
       agentmate configure-hooks [--providers codex,claude,agy] [--replace-hooks]
       agentmate configure-service
       agentmate hook --provider codex|claude|agy [--endpoint URL]
       agentmate statusline [--original command]
       agentmate version
Daemon options:
 -config PATH          Node configuration (default ~/.agentmate/config.json)
 -listen ADDRESS       Web panel (default 127.0.0.1:8765)
 -remote-listen ADDRESS Remote HTTPS (default 0.0.0.0:8766)
 -hook-listen ADDRESS   Windows loopback hooks (default 127.0.0.1:8768)
 -device-ports PORTS    Selected serial ports; default uses saved selection (none initially)
 -devices-enabled BOOL Enable local devices (default true)
 -bluetooth-enabled BOOL Enable Bluetooth device connections (default true)
 -session-timeout TIME  Override configured session inactivity timeout (default 5m)
 -log-level LEVEL      debug, info, warn, error
 -log-file PATH        Private runtime log
 -background           Detach Windows console
All nodes and firmware must use protocol 2. Proxy mode was removed.`)
}

func runConfigureService(args []string) {
	fs := flag.NewFlagSet("configure-service", flag.ExitOnError)
	_ = fs.Parse(args)
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "configure-service: unexpected arguments")
		os.Exit(2)
	}
	home, err := os.UserHomeDir()
	if err == nil {
		var executable string
		executable, err = os.Executable()
		if err == nil {
			err = install.ConfigureService(home, executable, os.Stdout)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "agentmate configure-service:", err)
		os.Exit(1)
	}
}

func runDaemon(args []string) {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	configPath := fs.String("config", "", "node configuration file")
	listen := fs.String("listen", "", "Web panel address")
	remoteListen := fs.String("remote-listen", "", "remote HTTPS address")
	hookListen := fs.String("hook-listen", "", "Windows local hook address")
	timeout := fs.Duration("session-timeout", nodeconfig.DefaultSessionTimeout, "override configured session inactivity timeout")
	levelName := fs.String("log-level", "info", "log level")
	ports := fs.String("device-ports", "", "comma-separated serial ports")
	devicesEnabled := fs.Bool("devices-enabled", true, "enable local devices")
	bluetoothEnabled := fs.Bool("bluetooth-enabled", true, "enable Bluetooth device connections")
	background := fs.Bool("background", false, "detach console")
	logFile := fs.String("log-file", "", "private runtime log")
	_ = fs.Parse(args)
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments; proxy mode was removed, use daemon")
		os.Exit(2)
	}
	level, err := parseLogLevel(*levelName)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	output := os.Stdout
	if *logFile != "" {
		if err = securestore.WriteLogDirectory(*logFile); err == nil {
			output, err = os.OpenFile(*logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		}
		if err == nil {
			err = securestore.Protect(*logFile, false)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer output.Close()
	}
	if *background {
		detachConsole()
	}
	logger := slog.New(plainlog.New(output, level))
	home, err := os.UserHomeDir()
	if err != nil {
		logger.Error("AgentMate startup failed", "error", err)
		os.Exit(1)
	}
	if *configPath == "" {
		*configPath = nodeconfig.DefaultPath(home)
	}
	cfg, err := nodeconfig.Load(*configPath)
	applyOverrides := func(cfg *nodeconfig.Config) {
		if *listen != "" {
			cfg.Listen = *listen
		}
		if *remoteListen != "" {
			cfg.RemoteListen = *remoteListen
		}
		if *hookListen != "" {
			cfg.HookListen = *hookListen
		}
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "session-timeout" {
				cfg.SessionTimeout = timeout.String()
			}
			if f.Name == "devices-enabled" {
				cfg.DevicesEnabled = *devicesEnabled
			}
			if f.Name == "bluetooth-enabled" {
				v := *bluetoothEnabled
				cfg.BluetoothEnabled = &v
			}
			if f.Name == "device-ports" {
				cfg.DevicePorts = []string{}
				for _, p := range strings.Split(*ports, ",") {
					if p = strings.TrimSpace(p); p != "" {
						cfg.DevicePorts = append(cfg.DevicePorts, p)
					}
				}
			}
		})
	}
	if err == nil {
		applyOverrides(&cfg)
		err = nodeconfig.Validate(cfg)
	}
	if err == nil {
		var access *httpapi.PanelAccess
		access, err = httpapi.LoadPanelAccess(filepath.Join(filepath.Dir(*configPath), "web-access.json"))
		if err == nil {
			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			for {
				err = serveUnified(ctx, home, *configPath, cfg, logger, access, *listen == "")
				if !errors.Is(err, errRestart) || ctx.Err() != nil {
					if errors.Is(err, errRestart) && ctx.Err() != nil {
						err = nil
					}
					break
				}
				cfg, err = nodeconfig.Load(*configPath)
				if err != nil {
					break
				}
				applyOverrides(&cfg)
				if err = nodeconfig.Validate(cfg); err != nil {
					break
				}
				logger.Info("AgentMate daemon restarting")
			}
		}
	}
	if err != nil {
		logger.Error("AgentMate daemon stopped", "error", err)
		os.Exit(1)
	}
}

var errRestart = errors.New("service restart requested")

func serveUnified(parent context.Context, home, configPath string, cfg nodeconfig.Config, logger *slog.Logger, panelAccess *httpapi.PanelAccess, listenEditable bool) error {
	// Never expose the first-password setup or session data on an unprotected listener.
	if !panelAccess.HasPassword() && nodeconfig.ExternalAccess(cfg.Listen) {
		_, port, _ := net.SplitHostPort(cfg.Listen)
		cfg.Listen = net.JoinHostPort("127.0.0.1", port)
		logger.Info("external web access deferred until password setup", "listen", cfg.Listen)
	}
	timeout, err := cfg.InactivityTimeout()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := make(chan struct{})
	defer close(stop)
	local := service.NewManager(timeout, logger)
	local.SetNodeID(cfg.NodeID)
	go local.RunExpiry(stop, 5*time.Second)
	usage := codexusage.New()
	go usage.Run(stop)
	peripherals := peripheral.New(logger)
	if err := peripherals.ConfigureDisplay(filepath.Join(filepath.Dir(configPath), "peripheral-display.json")); err != nil {
		return fmt.Errorf("initialize peripheral display: %w", err)
	}
	peripheralsDone := make(chan struct{})
	go func() { defer close(peripheralsDone); peripherals.Run(ctx) }()
	defer func() { cancel(); <-peripheralsDone }()
	go codexusage.RunSessionContext(stop, local, logger)
	manager, err := sources.New(configPath, local, usage, logger)
	if err != nil {
		return fmt.Errorf("initialize sources: %w", err)
	}
	// Command-line overrides apply to this invocation, without rewriting durable configuration.
	var devices *device.Manager
	var devicesDone chan struct{}
	if cfg.DevicesEnabled {
		devices, err = device.New(manager, manager.Usage(), logger, cfg.DevicePorts)
		if err != nil {
			return err
		}
		if err = devices.ConfigureBluetooth(cfg.NodeID, filepath.Join(filepath.Dir(configPath), "devices.json"), cfg.BluetoothActive(), device.NewSystemBLECentral(logger)); err != nil {
			return fmt.Errorf("initialize Bluetooth devices: %w", err)
		}
		devices.SetPeripherals(peripherals)
		devicesDone = make(chan struct{})
		go func() { defer close(devicesDone); devices.Run(ctx) }()
		defer func() { cancel(); <-devicesDone }()
	}
	access, cert, err := remote.LoadAccess(filepath.Join(filepath.Dir(configPath), "server.json"))
	if err != nil {
		return err
	}
	if access.ServerID != cfg.NodeID {
		return fmt.Errorf("node identity differs from access credentials")
	}
	remoteListener, err := net.Listen("tcp", cfg.RemoteListen)
	if err != nil {
		return fmt.Errorf("listen for subscriptions: %w", err)
	}
	defer remoteListener.Close()
	relay := remote.NewServer(local, usage, access, remote.AccessInfo{Port: remoteListener.Addr().String(), Token: access.Token, Fingerprint: remote.Fingerprint(cert)}, logger)
	go relay.Run(ctx)
	done := make(chan struct{})
	go func() { defer close(done); manager.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}()
	updates, updateErr := update.New(home, version.Version, cfg.Listen, logger)
	if updateErr != nil {
		logger.Warn("service updates unavailable", "error", updateErr)
	}
	restart := make(chan struct{}, 1)
	requestRestart := func() {
		select {
		case restart <- struct{}{}:
		default:
		}
	}
	var handler http.Handler
	if updates != nil {
		handler = httpapi.NewPanelWithPeripherals(ctx, local, manager, logger, devices, peripherals, relay, panelAccess, requestRestart, cfg.Listen, listenEditable, updates)
	} else {
		handler = httpapi.NewPanelWithPeripherals(ctx, local, manager, logger, devices, peripherals, relay, panelAccess, requestRestart, cfg.Listen, listenEditable)
	}
	web := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 64 << 10}
	defer web.Close()
	webListener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	defer webListener.Close()
	remoteHTTP := &http.Server{Handler: relay.Handler(), ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 64 << 10}
	defer remoteHTTP.Close()
	errors := make(chan error, 4)
	go func() { errors <- web.Serve(webListener) }()
	go func() {
		errors <- remoteHTTP.Serve(tls.NewListener(remoteListener, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}))
	}()
	var hookServer *http.Server
	if runtime.GOOS == "windows" {
		hookListener, e := net.Listen("tcp", cfg.HookListen)
		if e != nil {
			return fmt.Errorf("listen for local hooks: %w", e)
		}
		defer hookListener.Close()
		hookServer = &http.Server{Handler: httpapi.LocalHooks(local, logger), ReadHeaderTimeout: time.Second, MaxHeaderBytes: 64 << 10}
		defer hookServer.Close()
		go func() { errors <- hookServer.Serve(hookListener) }()
	} else {
		path := filepath.Join(filepath.Dir(configPath), "run", "agentmate.sock")
		listener, e := ipc.Listen(path)
		if e != nil {
			return e
		}
		defer listener.Close()
		hookServer = &http.Server{Handler: httpapi.LocalHooks(local, logger), ReadHeaderTimeout: time.Second}
		defer hookServer.Close()
		go func() { errors <- hookServer.Serve(listener) }()
	}
	logger.Info("AgentMate daemon starting", "version", version.Version, "listen", cfg.Listen, "remote_listen", cfg.RemoteListen, "sources", len(cfg.Sources))
	select {
	case err := <-errors:
		return err
	case <-restart:
		cancel()
		shutdown, cancelShutdown := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelShutdown()
		_ = remoteHTTP.Shutdown(shutdown)
		_ = hookServer.Shutdown(shutdown)
		_ = web.Shutdown(shutdown)
		return errRestart
	case <-ctx.Done():
		shutdown, cancelShutdown := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelShutdown()
		_ = remoteHTTP.Shutdown(shutdown)
		_ = hookServer.Shutdown(shutdown)
		return web.Shutdown(shutdown)
	}
}

func parseLogLevel(value string) (slog.Level, error) {
	switch value {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("invalid log level %q (want debug, info, warn, or error)", value)
	}
}

func runHook(args []string) {
	// ContinueOnError：解析失败时返回 error，而不是直接退出进程。
	// hook 是被 agent 拉起来的子进程，失败时应安静结束，避免打断 agent。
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
	// os.Stdin / Stdout / Stderr 都实现了 io.Reader 或 io.Writer。
	// 把它们传进去，是为了让 hook.Run 不直接依赖全局变量，测试时可以换成内存缓冲区。
	if err := hook.Run(*provider, *endpoint, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "agentmate hook:", err)
	}
}

func runStatusLine(args []string) {
	fs := flag.NewFlagSet("statusline", flag.ContinueOnError)
	original := fs.String("original", "", "previous status-line command")
	endpoint := fs.String("endpoint", hook.EndpointFromEnv(), "event endpoint")
	if fs.Parse(args) != nil {
		return
	}
	if err := hook.RunStatusLine(*endpoint, *original, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "agentmate statusline:", err)
	}
}

func runConfigureHooks(args []string) {
	fs := flag.NewFlagSet("configure-hooks", flag.ExitOnError)
	replaceHooks := fs.Bool("replace-hooks", false, "replace existing hooks instead of merging them")
	providers := fs.String("providers", "", "comma-separated providers")
	_ = fs.Parse(args)
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "configure-hooks: unexpected arguments")
		os.Exit(2)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot determine AgentMate executable path:", err)
		os.Exit(1)
	}
	// LookPath 是变量，类型为 func(string) (string, error)，默认指向 exec.LookPath。
	// 生产代码用它在 PATH 里找 claude / codex；测试可以换成假实现。
	if err := install.ConfigureProviders(home, install.LookPath, executable, os.Stdout, *replaceHooks, splitProviders(*providers)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("Hooks 配置完成。如 Codex 提示，请使用 /hooks 检查并信任新增 hooks。")
}

func splitProviders(value string) []string {
	out := []string{}
	for _, p := range strings.Split(value, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
func runInstall(args []string) {
	fs := flag.NewFlagSet("install", flag.ExitOnError)
	skip := fs.Bool("skip-hooks", false, "skip agent configuration")
	replace := fs.Bool("replace-hooks", false, "replace existing hooks")
	providers := fs.String("providers", "", "comma-separated providers")
	_ = fs.Parse(args)
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "install: unexpected arguments")
		os.Exit(2)
	}
	home, err := os.UserHomeDir()
	var executable string
	if err == nil {
		executable, err = os.Executable()
	}
	if err == nil {
		err = install.Install(home, executable, install.Options{SkipHooks: *skip, ReplaceHooks: *replace, Providers: splitProviders(*providers)}, os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "agentmate install:", err)
		os.Exit(1)
	}
}
