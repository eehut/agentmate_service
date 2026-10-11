package main

import (
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"agentmate/internal/plainlog"
	"agentmate/internal/securestore"
	"agentmate/internal/update"
)

func runUpdateApply(args []string) {
	fs := flag.NewFlagSet("update-apply", flag.ExitOnError)
	home := fs.String("home", "", "installed user's home")
	id := fs.String("id", "", "update transaction")
	_ = fs.Parse(args)
	if !filepath.IsAbs(*home) || *id == "" || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "invalid update handoff")
		os.Exit(2)
	}
	path := filepath.Join(*home, ".agentmate", "updates", "update.log")
	if err := securestore.WriteLogDirectory(path); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err = securestore.Protect(path, false); err != nil {
		f.Close()
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	logger := slog.New(plainlog.New(f, slog.LevelInfo))
	err = update.Apply(*home, *id, logger)
	if err != nil {
		logger.Error("service update failed", "error", err)
	}
	f.Close()
	if err != nil {
		os.Exit(1)
	}
}
