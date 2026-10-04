//go:build darwin || linux

package install

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestInstallerServiceIntegration(t *testing.T) {
	for _, platform := range []string{"Darwin", "Linux"} {
		for _, scenario := range []string{"success", "service-failure", "hook-failure", "replace-hooks", "proxy", "proxy-service-failure", "symlink"} {
			t.Run(platform+"/"+scenario, func(t *testing.T) {
				root := t.TempDir()
				home := filepath.Join(root, "home with spaces")
				bin := filepath.Join(root, "commands")
				if err := os.MkdirAll(bin, 0700); err != nil {
					t.Fatal(err)
				}
				script, err := os.ReadFile("../../install.sh")
				if err != nil {
					t.Fatal(err)
				}
				installer := filepath.Join(root, "install.sh")
				writeFixture(t, installer, string(script))
				writeFixture(t, filepath.Join(bin, "uname"), "#!/bin/sh\nprintf '%s\\n' \"$TEST_OS\"\n")
				writeFixture(t, filepath.Join(bin, "id"), "#!/bin/sh\ncase \"$1\" in -u) echo 501;; -un) echo testuser;; esac\n")
				source := filepath.Join(root, "agentmate")
				writeFixture(t, source, `#!/bin/sh
printf '%s\n' "$*" >> "$CALL_LOG"
case "$1" in
configure-hooks)
  if [ "$TEST_SCENARIO" = hook-failure ]; then exit 1; fi
  ;;
configure-service)
  if [ "$TEST_SCENARIO" = service-failure ] || [ "$TEST_SCENARIO" = proxy-service-failure ]; then
    echo 'service manager unavailable; logs: journalctl --user -u agentmate.service' >&2
    exit 1
  fi
  ;;
*) exit 2;;
esac
`)
				target := filepath.Join(home, ".agentmate", "bin", "agentmate")
				if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
					t.Fatal(err)
				}
				if scenario == "symlink" {
					if err := os.Symlink(source, target); err != nil {
						t.Fatal(err)
					}
				} else {
					writeFixture(t, target, "previous binary")
				}
				previous, err := os.Open(target)
				if err != nil {
					t.Fatal(err)
				}
				defer previous.Close()
				args := []string{installer}
				if strings.HasPrefix(scenario, "proxy") {
					args = append(args, "--mode", "proxy")
				}
				if scenario == "replace-hooks" {
					args = append(args, "--replace-hooks", source)
				}
				command := exec.Command("/bin/sh", args...)
				command.Env = installerEnvironment(map[string]string{
					"HOME": home, "PATH": bin + ":/usr/bin:/bin", "CALL_LOG": filepath.Join(root, "calls"),
					"TEST_OS": platform, "TEST_SCENARIO": scenario,
				})
				output, err := command.CombinedOutput()
				if scenario == "hook-failure" || scenario == "symlink" {
					if err == nil {
						t.Fatalf("expected install failure: %s", output)
					}
				} else if err != nil {
					t.Fatalf("unexpected install failure: %v: %s", err, output)
				}
				data, _ := os.ReadFile(filepath.Join(root, "calls"))
				calls := strings.FieldsFunc(strings.TrimSpace(string(data)), func(r rune) bool { return r == '\n' })
				expected := []string{}
				switch scenario {
				case "symlink":
				case "hook-failure":
					expected = []string{"configure-hooks"}
				case "proxy", "proxy-service-failure":
					expected = []string{"configure-service --mode proxy"}
				case "replace-hooks":
					expected = []string{"configure-hooks --replace-hooks", "configure-service"}
				default:
					expected = []string{"configure-hooks", "configure-service"}
				}
				if !reflect.DeepEqual(calls, expected) {
					t.Fatalf("unexpected installed binary calls: %v, want %v", calls, expected)
				}
				if scenario == "service-failure" || scenario == "proxy-service-failure" {
					for _, hint := range []string{"自启动未完成", "可手动启动", "configure-service", "journalctl"} {
						if !strings.Contains(string(output), hint) {
							t.Errorf("missing failure hint %q: %s", hint, output)
						}
					}
				} else if scenario == "success" || scenario == "replace-hooks" || scenario == "proxy" {
					if !strings.Contains(string(output), "用户级自启动已启用") {
						t.Fatalf("missing success message: %s", output)
					}
				}
				if scenario != "symlink" {
					assertPermissions(t, target, 0755)
					oldData, err := io.ReadAll(previous)
					if err != nil || string(oldData) != "previous binary" {
						t.Fatalf("binary was not replaced atomically: %q: %v", oldData, err)
					}
				}
				temporaries, _ := filepath.Glob(filepath.Join(filepath.Dir(target), ".agentmate-install.*"))
				if len(temporaries) != 0 {
					t.Fatalf("temporary binary was not cleaned: %v", temporaries)
				}
			})
		}
	}
}

func writeFixture(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0755); err != nil {
		t.Fatal(err)
	}
}

func installerEnvironment(overrides map[string]string) []string {
	var environment []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if _, replaced := overrides[key]; !replaced && key != "SUDO_USER" {
			environment = append(environment, entry)
		}
	}
	for key, value := range overrides {
		environment = append(environment, key+"="+value)
	}
	return environment
}
