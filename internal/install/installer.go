package install

import (
	"agentmate/internal/adapter"
	"agentmate/internal/nodeconfig"
	"agentmate/internal/securestore"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

type Options struct {
	SkipHooks    bool
	ReplaceHooks bool
	Providers    []string
}

func Install(home, executable string, options Options, output io.Writer) error {
	if !filepath.IsAbs(home) || !filepath.IsAbs(executable) {
		return fmt.Errorf("installation paths must be absolute")
	}
	if runtime.GOOS != "windows" && (os.Getuid() == 0 || os.Getenv("SUDO_USER") != "") {
		return fmt.Errorf("run installer as your regular user without sudo")
	}
	for _, provider := range options.Providers {
		if _, ok := adapter.Get(provider); !ok {
			return fmt.Errorf("unknown provider %q", provider)
		}
	}
	info, err := os.Lstat(executable)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("binary must be a regular file")
	}
	if runtime.GOOS == "windows" {
		if err = stopWindowsTasks(home); err != nil {
			return err
		}
	}
	target := filepath.Join(home, ".agentmate", "bin", "agentmate")
	if runtime.GOOS == "windows" {
		target += ".exe"
	}
	if target != executable {
		data, err := os.ReadFile(executable)
		if err != nil {
			return err
		}
		if err = securestore.WriteExecutable(target, data); err != nil {
			return fmt.Errorf("install binary: %w", err)
		}
	}
	config, err := nodeconfig.Load(nodeconfig.DefaultPath(home))
	if err != nil {
		return err
	}
	fmt.Fprintln(output, "程序已安装：", target)
	for _, source := range config.Sources {
		fmt.Fprintf(output, "远程来源：%s（enabled=%t）\n", source.Name, source.Enabled)
	}
	if !options.SkipHooks {
		if err = ConfigureProviders(home, LookPath, target, output, options.ReplaceHooks, options.Providers); err != nil {
			return err
		}
	}
	if err = ConfigureService(home, target, output); err != nil {
		fmt.Fprintf(output, "自启动未完成：%v\n可手动启动：%s daemon\n", err, target)
		return fmt.Errorf("configure login service: %w", err)
	}
	return nil
}
