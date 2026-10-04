//go:build !windows

package install

func stopWindowsTasks(string) error { return nil }
