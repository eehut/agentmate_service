package install

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"
)

const serviceLabel = "com.agentmate.daemon"

type serviceCommand struct {
	name string
	args []string
}

type serviceSpec struct {
	path, contents, logDir string
	logNames               []string
	probe                  serviceCommand
	loaded, unload         serviceCommand
	commands               []serviceCommand
	status                 serviceCommand
	running                func(string) bool
	logHint                string
}

type commandRunner func(context.Context, string, ...string) (string, error)

// ConfigureService installs and starts the current user's login service.
// A failure is returned to the CLI; install.sh treats it as a partial installation.
func ConfigureService(home, executable string, output io.Writer) error {
	if runtime.GOOS != "windows" && os.Getuid() == 0 || os.Getenv("SUDO_USER") != "" {
		return fmt.Errorf("run configure-service as your regular user, without sudo")
	}
	for _, path := range []string{home, executable} {
		if !filepath.IsAbs(path) || strings.ContainsFunc(path, unicode.IsControl) {
			return fmt.Errorf("service paths must be absolute and contain no control characters: %q", path)
		}
	}
	info, err := os.Stat(executable)
	if err != nil {
		return fmt.Errorf("inspect service executable: %w", err)
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0) {
		return fmt.Errorf("service executable is not an executable regular file: %s", executable)
	}
	if runtime.GOOS == "windows" {
		return configureWindowsPlatform(home, executable, output)
	}
	if err := removeLegacyService(home, output); err != nil {
		return err
	}
	spec, err := platformService(home, executable)
	if err != nil {
		return err
	}
	fmt.Fprintf(output, "服务配置：%s\n日志查看：%s\n", spec.path, spec.logHint)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return configureService(ctx, spec, runServiceCommand, output)
}

func runServiceCommand(ctx context.Context, name string, args ...string) (string, error) {
	return runServiceCommandTimeout(ctx, 10*time.Second, name, args...)
}

func runServiceCommandTimeout(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	commandContext, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, err := exec.CommandContext(commandContext, name, args...).CombinedOutput()
	if err != nil {
		return string(data), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(data)))
	}
	return string(data), nil
}

func configureService(ctx context.Context, spec serviceSpec, run commandRunner, output io.Writer) error {
	execute := func(command serviceCommand) (string, error) {
		return run(ctx, command.name, command.args...)
	}
	if _, err := execute(spec.probe); err != nil {
		return fmt.Errorf("user service manager unavailable: %w", err)
	}
	if spec.logDir != "" {
		if err := os.MkdirAll(spec.logDir, 0700); err != nil {
			return fmt.Errorf("create service log directory: %w", err)
		}
		names := spec.logNames
		if len(names) == 0 {
			names = []string{"daemon.log", "daemon.err.log"}
		}
		for _, name := range names {
			path := filepath.Join(spec.logDir, name)
			if err := checkServiceFile(path); err != nil {
				return err
			}
			file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				return fmt.Errorf("prepare service log: %w", err)
			}
			err = file.Chmod(0600)
			closeErr := file.Close()
			if err != nil {
				return fmt.Errorf("set service log permissions: %w", err)
			}
			if closeErr != nil {
				return fmt.Errorf("close service log: %w", closeErr)
			}
		}
	}
	if err := writeServiceFile(spec.path, []byte(spec.contents), output); err != nil {
		return err
	}
	if spec.loaded.name != "" {
		if _, err := execute(spec.loaded); err == nil {
			if _, err := execute(spec.unload); err != nil {
				return fmt.Errorf("unload previous service: %w", err)
			}
		}
	}
	for _, command := range spec.commands {
		if _, err := execute(command); err != nil {
			return fmt.Errorf("activate user service: %w", err)
		}
	}
	statusContext, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		status, err := run(statusContext, spec.status.name, spec.status.args...)
		if err == nil && spec.running(status) {
			fmt.Fprintln(output, "用户级自启动已启用，服务正在运行。")
			return nil
		}
		lastErr := err
		if lastErr == nil {
			lastErr = fmt.Errorf("service is not running")
		}
		select {
		case <-statusContext.Done():
			return fmt.Errorf("verify service startup (see %s): %w", spec.logHint, lastErr)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func checkServiceFile(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect service file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to replace non-regular service file: %s", path)
	}
	return nil
}

func writeServiceFile(path string, data []byte, output io.Writer) error {
	if err := checkServiceFile(path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("create service config directory: %w", err)
	}
	if err := backupExisting(path, output); err != nil {
		return fmt.Errorf("backup service config: %w", err)
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".agentmate-service-*")
	if err != nil {
		return fmt.Errorf("create temporary service config: %w", err)
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil {
		return fmt.Errorf("write service config: %w", writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close service config: %w", closeErr)
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return fmt.Errorf("replace service config: %w", err)
	}
	fmt.Fprintf(output, "服务配置已写入：%s\n", path)
	return nil
}

func servicePATH(home string) string {
	return filepath.Join(home, ".agentmate", "bin") + ":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
}

func xmlText(value string) string {
	var escaped strings.Builder
	_ = xml.EscapeText(&escaped, []byte(value))
	return escaped.String()
}

// systemdQuoted escapes unit specifiers as well as the unit-file string syntax.
func systemdQuoted(value string) string {
	value = strings.ReplaceAll(value, "\\", "\\\\")
	value = strings.ReplaceAll(value, "\"", "\\\"")
	value = strings.ReplaceAll(value, "%", "%%")
	return "\"" + value + "\""
}

// Renderers are platform-neutral so both formats can be tested on either OS.
func darwinService(home, executable string, uid int) serviceSpec {
	return darwinServiceSpec(home, executable, uid)
}

func darwinServiceSpec(home, executable string, uid int) serviceSpec {
	mode := "daemon"
	label := serviceLabel
	arguments := "<string>daemon</string>"
	path := filepath.Join(home, "Library", "LaunchAgents", label+".plist")
	logs := filepath.Join(home, ".agentmate", "logs")
	domain := fmt.Sprintf("gui/%d", uid)
	target := domain + "/" + label
	return serviceSpec{
		path: path, logDir: logs, logNames: []string{mode + ".log", mode + ".err.log"},
		contents: fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string>%s</array>
<key>WorkingDirectory</key><string>%s</string>
<key>EnvironmentVariables</key><dict><key>HOME</key><string>%s</string><key>PATH</key><string>%s</string></dict>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
<key>ThrottleInterval</key><integer>5</integer>
<key>StandardOutPath</key><string>%s</string>
<key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`, label, xmlText(executable), arguments, xmlText(home), xmlText(home), xmlText(servicePATH(home)), xmlText(filepath.Join(logs, mode+".log")), xmlText(filepath.Join(logs, mode+".err.log"))),
		probe:  serviceCommand{"launchctl", []string{"print", domain}},
		loaded: serviceCommand{"launchctl", []string{"print", target}},
		unload: serviceCommand{"launchctl", []string{"bootout", target}},
		commands: []serviceCommand{
			{"launchctl", []string{"enable", target}},
			{"launchctl", []string{"bootstrap", domain, path}},
			{"launchctl", []string{"kickstart", target}},
		},
		status: serviceCommand{"launchctl", []string{"print", target}},
		running: func(status string) bool {
			for _, line := range strings.Split(status, "\n") {
				if strings.TrimSpace(line) == "state = running" {
					return true
				}
			}
			return false
		},
		logHint: logs,
	}
}

func linuxService(home, executable, configHome string) (serviceSpec, error) {
	return linuxServiceSpec(home, executable, configHome)
}

func linuxServiceSpec(home, executable, configHome string) (serviceSpec, error) {
	unit := "agentmate.service"
	arguments := "daemon"
	if configHome == "" {
		configHome = filepath.Join(home, ".config")
	}
	if !filepath.IsAbs(configHome) || strings.ContainsFunc(configHome, unicode.IsControl) {
		return serviceSpec{}, fmt.Errorf("XDG_CONFIG_HOME must be an absolute path without control characters")
	}
	// The ':' command prefix disables systemd environment expansion, keeping
	// literal dollar signs in executable paths intact.
	return serviceSpec{
		path: filepath.Join(configHome, "systemd", "user", unit),
		contents: fmt.Sprintf(`[Unit]
Description=AgentMate local daemon

[Service]
Type=simple
ExecStart=%s %s
WorkingDirectory=~
Environment=%s
Environment=%s
Restart=on-failure
RestartSec=5
TimeoutStopSec=10
UMask=0077
StandardOutput=journal
StandardError=journal

[Install]
WantedBy=default.target
`, systemdQuoted(":"+executable), arguments, systemdQuoted("HOME="+home), systemdQuoted("PATH="+servicePATH(home))),
		probe: serviceCommand{"systemctl", []string{"--user", "show-environment"}},
		commands: []serviceCommand{
			{"systemctl", []string{"--user", "daemon-reload"}},
			{"systemctl", []string{"--user", "enable", unit}},
			{"systemctl", []string{"--user", "restart", unit}},
		},
		status:  serviceCommand{"systemctl", []string{"--user", "is-active", unit}},
		running: func(status string) bool { return strings.TrimSpace(status) == "active" },
		logHint: "journalctl --user -u " + unit,
	}, nil
}
