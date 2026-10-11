// Package securestore owns private configuration files, including backups.
package securestore

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

func Read(path string, value any) error {
	if err := Check(path); err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("read configuration: %w", err)
	}
	return nil
}

func Check(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("configuration must be a regular file")
	}
	return Protect(path, false)
}

func Write(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return WriteBytes(path, append(data, '\n'))
}

func WriteBytes(path string, data []byte) error {
	return writeBytes(path, data, 0600)
}

// WriteExecutable publishes an executable atomically, without changing the
// permissions of the currently installed binary before replacement succeeds.
func WriteExecutable(path string, data []byte) error {
	return writeBytes(path, data, 0755)
}

// ProtectExecutable restricts a private executable without removing execution
// permission. Windows uses the current-user/SYSTEM ACL instead of Unix modes.
func ProtectExecutable(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("executable must be a regular file")
	}
	if err := Protect(path, false); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		return os.Chmod(path, 0700)
	}
	return nil
}

func writeBytes(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("configuration directory must be a directory")
	}
	if err := Protect(dir, true); err != nil {
		return err
	}
	if existing, err := os.Lstat(path); err == nil {
		if !existing.Mode().IsRegular() {
			return fmt.Errorf("destination must be a regular file")
		}
		if mode == 0600 || runtime.GOOS == "windows" {
			if err := Check(path); err != nil {
				return err
			}
		}
		old, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		backup := path + ".agentmate-" + time.Now().UTC().Format("20060102T150405.000000000") + ".bak"
		if err := writeNew(backup, old); err != nil {
			return fmt.Errorf("backup configuration: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(dir, ".agentmate-config-*")
	if err != nil {
		return err
	}
	temporary := f.Name()
	defer os.Remove(temporary)
	if err := Protect(temporary, false); err != nil {
		f.Close()
		return err
	}
	if runtime.GOOS != "windows" {
		if err := f.Chmod(mode); err != nil {
			f.Close()
			return err
		}
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := replaceFile(temporary, path); err != nil {
		return fmt.Errorf("replace configuration: %w", err)
	}
	return nil
}

func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := Protect(path, false); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	return f.Sync()
}

func WriteLogDirectory(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := Protect(dir, true); err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		return Check(path)
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}
