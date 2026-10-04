package securestore

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPrivateAtomicWriteAndBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private", "config.json")
	if err := Write(path, map[string]int{"value": 1}); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, map[string]int{"value": 2}); err != nil {
		t.Fatal(err)
	}
	var got map[string]int
	if err := Read(path, &got); err != nil || got["value"] != 2 {
		t.Fatalf("read: %v %v", got, err)
	}
	backups, err := filepath.Glob(path + ".agentmate-*.bak")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups %v %v", backups, err)
	}
	if err := Read(backups[0], &got); err != nil || got["value"] != 1 {
		t.Fatalf("backup %v %v", got, err)
	}
	if runtime.GOOS != "windows" {
		for _, file := range []string{path, backups[0]} {
			info, _ := os.Stat(file)
			if info.Mode().Perm() != 0600 {
				t.Fatalf("permissions: %v", info.Mode())
			}
		}
	}
}
func TestRejectsSymlinkConfiguration(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires platform privileges")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "other.json")
	if err := os.WriteFile(target, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := Write(link, map[string]int{"value": 1}); err == nil {
		t.Fatal("accepted a symlink")
	}
}

func TestAtomicExecutableReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bin", "agentmate")
	if err := WriteExecutable(path, []byte("old executable")); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutable(path, []byte("new executable")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "new executable" {
		t.Fatal(string(data), err)
	}
	backups, err := filepath.Glob(path + ".agentmate-*.bak")
	if err != nil || len(backups) != 1 {
		t.Fatal(backups, err)
	}
	data, err = os.ReadFile(backups[0])
	if err != nil || string(data) != "old executable" {
		t.Fatal(string(data), err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0755 {
			t.Fatalf("executable permissions: %v %v", info, err)
		}
	}
}
