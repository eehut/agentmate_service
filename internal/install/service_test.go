package install

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestServiceFormats(t *testing.T) {
	home := `/tmp/user space&<>"'%$\home`
	executable := filepath.Join(home, ".agentmate", "bin", "agentmate")
	t.Run("launchd", func(t *testing.T) {
		spec := darwinService(home, executable, 501)
		var plist struct {
			Dict struct {
				Strings []string `xml:"string"`
				Array   struct {
					Strings []string `xml:"string"`
				} `xml:"array"`
				Dicts []struct {
					Strings []string `xml:"string"`
				} `xml:"dict"`
			} `xml:"dict"`
		}
		if err := xml.Unmarshal([]byte(spec.contents), &plist); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(plist.Dict.Array.Strings, []string{executable, "daemon"}) {
			t.Fatalf("incorrect program arguments: %v", plist.Dict.Array.Strings)
		}
		if !reflect.DeepEqual(plist.Dict.Dicts[0].Strings, []string{home, servicePATH(home)}) {
			t.Fatalf("incorrect service environment: %v", plist.Dict.Dicts)
		}
		if !reflect.DeepEqual(plist.Dict.Strings, []string{serviceLabel, home, filepath.Join(spec.logDir, "daemon.log"), filepath.Join(spec.logDir, "daemon.err.log")}) {
			t.Fatalf("incorrect plist paths: %v", plist.Dict.Strings)
		}
		if !spec.running("\tstate = running\n\tpid = 123\n") || spec.running("state = waiting\n") {
			t.Fatal("incorrect launchctl state detection")
		}
		if plutil, err := exec.LookPath("plutil"); err == nil {
			path := filepath.Join(t.TempDir(), "service.plist")
			if err := os.WriteFile(path, []byte(spec.contents), 0600); err != nil {
				t.Fatal(err)
			}
			if data, err := exec.Command(plutil, "-lint", "--", path).CombinedOutput(); err != nil {
				t.Fatalf("invalid launchd plist: %s: %v", data, err)
			}
		}
	})
	t.Run("systemd", func(t *testing.T) {
		spec, err := linuxService(home, executable, "/tmp/custom config")
		if err != nil {
			t.Fatal(err)
		}
		if spec.path != "/tmp/custom config/systemd/user/agentmate.service" {
			t.Fatalf("unexpected XDG path: %s", spec.path)
		}
		for _, expected := range []string{
			`ExecStart=":/tmp/user space&<>\"'%%$\\home/.agentmate/bin/agentmate" daemon`,
			`WorkingDirectory=~`,
			`Environment="HOME=/tmp/user space&<>\"'%%$\\home"`,
			"Type=simple", "Restart=on-failure", "RestartSec=5", "WantedBy=default.target", "StandardOutput=journal",
		} {
			if !strings.Contains(spec.contents, expected) {
				t.Errorf("missing %q in unit:\n%s", expected, spec.contents)
			}
		}
		if !spec.running("active\n") || spec.running("inactive\n") {
			t.Fatal("incorrect systemd state detection")
		}
		fallback, err := linuxService(home, executable, "")
		if err != nil || fallback.path != filepath.Join(home, ".config", "systemd", "user", "agentmate.service") {
			t.Fatalf("invalid default config path: %s: %v", fallback.path, err)
		}
		for _, config := range []string{"relative", "/tmp/new\nline"} {
			if _, err := linuxService(home, executable, config); err == nil {
				t.Fatalf("accepted invalid XDG_CONFIG_HOME: %q", config)
			}
		}
	})
}

func TestConfigureServiceCommandSequenceAndReinstall(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			home := t.TempDir()
			executable := filepath.Join(home, ".agentmate", "bin", "agentmate")
			var spec serviceSpec
			var expected []string
			if platform == "darwin" {
				spec = darwinService(home, executable, 501)
				expected = []string{
					"launchctl print gui/501", "launchctl print gui/501/" + serviceLabel,
					"launchctl enable gui/501/" + serviceLabel,
					"launchctl bootstrap gui/501 " + spec.path,
					"launchctl kickstart gui/501/" + serviceLabel,
					"launchctl print gui/501/" + serviceLabel,
				}
			} else {
				spec, _ = linuxService(home, executable, "")
				expected = []string{
					"systemctl --user show-environment", "systemctl --user daemon-reload",
					"systemctl --user enable agentmate.service", "systemctl --user restart agentmate.service",
					"systemctl --user is-active agentmate.service",
				}
			}
			for attempt := 0; attempt < 2; attempt++ {
				var calls []string
				runner := func(ctx context.Context, name string, args ...string) (string, error) {
					calls = append(calls, name+" "+strings.Join(args, " "))
					if platform == "darwin" && len(calls) == 2 && attempt == 0 {
						return "", errors.New("service not loaded")
					}
					if platform == "linux" {
						return "active\n", nil
					}
					return "state = running\n", nil
				}
				var output strings.Builder
				if err := configureService(context.Background(), spec, runner, &output); err != nil {
					t.Fatal(err)
				}
				want := append([]string(nil), expected...)
				if platform == "darwin" && attempt == 1 {
					want = append(want[:2:2], append([]string{"launchctl bootout gui/501/" + serviceLabel}, want[2:]...)...)
				}
				if !reflect.DeepEqual(calls, want) {
					t.Fatalf("incorrect command sequence:\n%v\nwant: %v", calls, want)
				}
				assertPermissions(t, spec.path, 0600)
				if spec.logDir != "" {
					assertPermissions(t, spec.logDir, 0700)
					assertPermissions(t, filepath.Join(spec.logDir, "daemon.log"), 0600)
					assertPermissions(t, filepath.Join(spec.logDir, "daemon.err.log"), 0600)
				}
				data, err := os.ReadFile(spec.path)
				if err != nil || string(data) != spec.contents {
					t.Fatalf("incorrect service config: %s: %v", data, err)
				}
				if attempt == 1 && !strings.Contains(output.String(), "已创建配置备份") {
					t.Fatal("reinstallation did not report backup")
				}
			}
			backups, _ := filepath.Glob(spec.path + ".agentmate-*.bak")
			if len(backups) != 1 {
				t.Fatalf("expected one backup: %v", backups)
			}
			assertPermissions(t, backups[0], 0600)
		})
	}
}

func TestConfigureServiceFailures(t *testing.T) {
	failure := errors.New("injected service failure")
	for _, platform := range []string{"darwin", "linux"} {
		for _, stage := range []string{"manager", "write", "activate", "status", "unload"} {
			if stage == "unload" && platform != "darwin" {
				continue
			}
			t.Run(platform+"/"+stage, func(t *testing.T) {
				home := t.TempDir()
				var spec serviceSpec
				if platform == "darwin" {
					spec = darwinService(home, "/tmp/agentmate", 501)
				} else {
					spec, _ = linuxService(home, "/tmp/agentmate", "")
				}
				if stage == "write" {
					if err := os.MkdirAll(spec.path, 0700); err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var calls int
				runner := func(_ context.Context, name string, args ...string) (string, error) {
					calls++
					command := serviceCommand{name, args}
					if (stage == "manager" && calls == 1) || (stage == "activate" && reflect.DeepEqual(command, spec.commands[0])) {
						return "", failure
					}
					if stage == "unload" && reflect.DeepEqual(command, spec.unload) {
						return "", failure
					}
					// The first target query on macOS detects whether the service was loaded.
					if stage == "status" && reflect.DeepEqual(command, spec.status) && (platform == "linux" || calls > 2) {
						cancel()
						return "", failure
					}
					return "", nil
				}
				var output strings.Builder
				err := configureService(ctx, spec, runner, &output)
				if err == nil || strings.Contains(output.String(), "服务正在运行") {
					t.Fatalf("expected unsuccessful service configuration: %v: %s", err, output.String())
				}
				if stage != "write" && !errors.Is(err, failure) {
					t.Fatalf("lost wrapped failure: %v", err)
				}
				if stage == "manager" {
					if _, err := os.Stat(spec.path); !os.IsNotExist(err) || calls != 1 {
						t.Fatal("manager failure should not create config or activate service")
					}
				}
				if stage == "write" && calls != 1 {
					t.Fatal("write failure must not activate service")
				}
			})
		}
	}
}

func TestServiceFileSafetyAndBackup(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "service")
	if err := os.WriteFile(path, []byte("custom settings"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := writeServiceFile(path, []byte("updated settings"), io.Discard); err != nil {
		t.Fatal(err)
	}
	backups, _ := filepath.Glob(path + ".agentmate-*.bak")
	if len(backups) != 1 {
		t.Fatalf("missing backup: %v", backups)
	}
	data, err := os.ReadFile(backups[0])
	if err != nil || string(data) != "custom settings" {
		t.Fatalf("backup did not preserve original: %s: %v", data, err)
	}
	assertPermissions(t, path, 0600)
	assertPermissions(t, backups[0], 0600)
	link := filepath.Join(directory, "linked-service")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := writeServiceFile(link, []byte("unsafe"), io.Discard); err == nil {
		t.Fatal("overwrote a symlink")
	}
	data, _ = os.ReadFile(path)
	if string(data) != "updated settings" {
		t.Fatal("symlink target changed")
	}
	temporaryFiles, _ := filepath.Glob(filepath.Join(directory, ".agentmate-service-*"))
	if len(temporaryFiles) != 0 {
		t.Fatalf("temporary config was not cleaned: %v", temporaryFiles)
	}
}

func TestConfigureServiceRejectsInvalidInputs(t *testing.T) {
	if os.Getuid() == 0 {
		if err := ConfigureService(t.TempDir(), "/missing/agentmate", io.Discard); err == nil || !strings.Contains(err.Error(), "without sudo") {
			t.Fatalf("root installation was not rejected: %v", err)
		}
		return
	}
	t.Setenv("SUDO_USER", "")
	home := t.TempDir()
	for _, paths := range [][2]string{
		{"relative", "/tmp/agentmate"},
		{home, "relative"},
		{home + "\n", "/tmp/agentmate"},
		{home, "/missing/agentmate"},
		{home, home},
	} {
		if err := ConfigureService(paths[0], paths[1], io.Discard); err == nil {
			t.Fatalf("accepted invalid service inputs: %q", paths)
		}
	}
	file := filepath.Join(home, "agentmate")
	if err := os.WriteFile(file, []byte("not executable"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ConfigureService(home, file, io.Discard); err == nil {
		t.Fatal("accepted a non-executable binary")
	}
	t.Setenv("SUDO_USER", "another-user")
	if err := ConfigureService(home, file, io.Discard); err == nil || !strings.Contains(err.Error(), "without sudo") {
		t.Fatalf("sudo installation was not rejected: %v", err)
	}
}

func TestRunServiceCommandDiagnostics(t *testing.T) {
	data, err := runServiceCommand(context.Background(), "agentmate-missing-service-manager-command")
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("missing service manager error was not preserved: %q: %v", data, err)
	}
	data, err = runServiceCommand(context.Background(), "go", "agentmate-invalid-subcommand")
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) || data == "" || !strings.Contains(err.Error(), strings.TrimSpace(data)) {
		t.Fatalf("service manager diagnostics were not preserved: %q: %v", data, err)
	}
}

func assertPermissions(t *testing.T, path string, expected os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != expected {
		t.Fatalf("incorrect permissions on %s: %o, want %o", path, info.Mode().Perm(), expected)
	}
}
