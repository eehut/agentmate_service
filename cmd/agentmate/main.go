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
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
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
	"agentmate/internal/plainlog"
	"agentmate/internal/remote"
	"agentmate/internal/service"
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
		case "hook":
			// 切片表达式 a[2:] 表示从下标 2 到末尾，这里把子命令后面的 flag 切出去。
			runHook(os.Args[2:])
			return
		case "statusline":
			runStatusLine(os.Args[2:])
			return
		case "configure-hooks":
			runConfigureHooks(os.Args[2:])
			return
		case "configure-service":
			runConfigureService(os.Args[2:])
			return
		case "proxy":
			runProxy(os.Args[2:])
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
	name := os.Args[0]
	fmt.Fprintf(output, `AgentMate collects Codex and Claude Code lifecycle hooks and reports agent session status.

Usage:
  %s [daemon] [options]
  %s hook --provider codex|claude [options]
  %s statusline [--original command]
  %s configure-hooks [--replace-hooks]
  %s configure-service
  %s version
  %s --help

Commands:
  proxy            Manage USB devices and connect to remote servers
  daemon           Run the local HTTP daemon (default command)
  hook             Process a provider hook event from stdin
  statusline       Forward Claude Code context usage from stdin
  configure-hooks  Install hooks for detected providers
  configure-service  Enable and start the current user's login service
  version          Print the service version

Daemon options:
  -listen string             Listen address (default 127.0.0.1:8765)
  -session-timeout duration  Session inactivity timeout (default 5m)
  -log-level string          Log level: debug, info, warn, or error (default info)
  -device-ports string       Comma-separated serial ports to probe (default automatic USB scan)
  -devices-enabled bool     Enable local devices (default true)
  -proxy-enabled bool       Enable HTTPS proxy connections (default true)
  -proxy-listen string      Proxy HTTPS address (default 0.0.0.0:8766)

Proxy options:
  -listen string            Local Web address (default 127.0.0.1:8767)
  -config string            Private proxy configuration file
  -server string            HTTPS server origin; may be repeated
  -device-ports string      Comma-separated serial ports
  -log-file string          Append runtime logs to a private file

Configure-service options:
  -mode string              daemon (default) or proxy
  -config string            Proxy configuration file

Hook options:
  -provider string  Provider name: codex or claude (required)
  -endpoint string  Event endpoint (default Unix socket; AGENTMATE_ENDPOINT overrides)

Configure-hooks options:
  --replace-hooks   Replace existing hooks instead of merging them
`, name, name, name, name, name, name, name)
}

func runConfigureService(args []string) {
	fs := flag.NewFlagSet("configure-service", flag.ExitOnError)
	mode := fs.String("mode", "daemon", "daemon or proxy")
	config := fs.String("config", "", "proxy configuration file")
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
			err = install.ConfigureServiceMode(home, executable, *mode, *config, os.Stdout)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "agentmate configure-service:", err)
		os.Exit(1)
	}
}

func runDaemon(args []string) {
	// flag 包默认使用进程级的全局 FlagSet。这里单独 NewFlagSet，
	// 让 daemon 和 hook 各自解析自己的参数，互不覆盖。
	// ExitOnError：解析失败时打印用法并以状态码 2 退出。
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	// String / Duration 返回的是指针 *string、*time.Duration，默认值写在第二个参数。
	// 后面用 *listen、*timeout 解引用，拿到用户传入或默认的值。
	listen := fs.String("listen", "127.0.0.1:8765", "listen address")
	timeout := fs.Duration("session-timeout", 5*time.Minute, "session inactivity timeout")
	logLevelName := fs.String("log-level", "info", "log level: debug, info, warn, or error")
	devicePorts := fs.String("device-ports", "", "comma-separated device serial ports")
	localDevices := fs.Bool("devices-enabled", true, "enable local devices")
	proxyEnabled := fs.Bool("proxy-enabled", true, "enable remote proxy connections")
	proxyListen := fs.String("proxy-listen", "0.0.0.0:8766", "proxy HTTPS address")
	_ = fs.Parse(args) // ExitOnError 模式下解析失败会直接退出，这里的 error 到不了。
	logLevel, err := parseLogLevel(*logLevelName)
	if err != nil {
		fmt.Fprintln(os.Stderr, "agentmate daemon:", err)
		os.Exit(2)
	}
	logger := slog.New(plainlog.New(os.Stdout, logLevel))
	if err := serveDaemon(*listen, *timeout, logger, *devicePorts, *localDevices, *proxyEnabled, *proxyListen); err != nil {
		logger.Error("AgentMate daemon stopped", "error", err)
		os.Exit(1)
	}
}

func serveDaemon(address string, timeout time.Duration, logger *slog.Logger, portList string, localDevices, proxyEnabled bool, proxyAddress string) error {
	tcpListener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	defer tcpListener.Close()
	socketPath, err := ipc.DefaultSocketPath()
	if err != nil {
		return err
	}
	unixListener, err := ipc.Listen(socketPath)
	if err != nil {
		return err
	}
	defer unixListener.Close()
	// NewManager 返回 *Manager。方法定义在指针接收者上，
	// 这样 HTTP 处理和后台扫描共享同一份会话表，而不是各自拿到一份拷贝。
	manager := service.NewManager(timeout, logger)
	// chan struct{} 是只用来发信号的 channel：struct{} 不占内存，也不携带数据。
	// 无缓冲 channel 必须有接收方才会发送成功；这里不用发送，而是靠 close 广播退出。
	stop := make(chan struct{})
	defer close(stop) // defer 把调用推迟到当前函数返回时执行，用来通知后台 goroutine 退出。
	// go 启动一个 goroutine（由运行时调度的轻量线程）。RunExpiry 会一直循环，直到 stop 被关闭。
	go manager.RunExpiry(stop, 5*time.Second)
	usage := codexusage.New()
	go usage.Run(stop)
	go codexusage.RunSessionContext(stop, manager)
	var ports []string
	if portList != "" {
		for _, p := range strings.Split(portList, ",") {
			p = strings.TrimSpace(p)
			if p != "" {
				ports = append(ports, p)
			}
		}
	}
	var devices *device.Manager
	if localDevices {
		devices, err = device.New(manager, usage, logger, ports)
		if err != nil {
			return fmt.Errorf("initialize devices: %w", err)
		}
	}
	deviceContext, cancelDevices := context.WithCancel(context.Background())
	defer cancelDevices()
	if devices != nil {
		go devices.Run(deviceContext)
	}
	serveErrors := make(chan error, 3)
	var relay *remote.Server
	var proxyServer *http.Server
	if proxyEnabled {
		home, homeErr := os.UserHomeDir()
		if homeErr != nil {
			return homeErr
		}
		access, cert, accessErr := remote.LoadAccess(remote.DefaultAccessPath(home))
		if accessErr != nil {
			return accessErr
		}
		listener, listenErr := net.Listen("tcp", proxyAddress)
		if listenErr != nil {
			return fmt.Errorf("listen for proxies: %w", listenErr)
		}
		defer listener.Close()
		relay = remote.NewServer(manager, usage, access, remote.AccessInfo{Port: listener.Addr().String(), Token: access.Token, Fingerprint: remote.Fingerprint(cert)}, logger)
		go relay.Run(deviceContext)
		proxyServer = &http.Server{Handler: relay.Handler(), ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 64 << 10}
		defer proxyServer.Close()
		go func() {
			serveErrors <- proxyServer.Serve(tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}))
		}()
		logger.Info("proxy listener starting", "listen", proxyAddress)
	}
	server := &http.Server{Handler: httpapi.NewDaemon(manager, logger, usage, devices, relay), ReadHeaderTimeout: 10 * time.Second}
	go func() { serveErrors <- server.Serve(tcpListener) }()
	go func() { serveErrors <- server.Serve(unixListener) }()
	logger.Info("AgentMate daemon starting",
		"version", version.Version,
		"listen", address,
		"socket", socketPath,
		"session_timeout", timeout.String(),
		"device_ports", len(ports),
	)
	signalContext, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	select {
	case err := <-serveErrors:
		_ = server.Close()
		return err
	case <-signalContext.Done():
		cancelDevices()
		shutdownContext, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if proxyServer != nil {
			_ = proxyServer.Shutdown(shutdownContext)
		}
		return server.Shutdown(shutdownContext)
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
	if err := install.ConfigureHooks(home, install.LookPath, executable, os.Stdout, *replaceHooks); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("Hooks 配置完成。如 Codex 提示，请使用 /hooks 检查并信任新增 hooks。")
}
