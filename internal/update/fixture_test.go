package update

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
)

const fixtureMarker = "\nAGENTMATE_TEST_VERSION="

// Native Windows candidates are copies of this test executable with a version
// trailer. The version-only entry point avoids requiring a shell on Windows.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		exe, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		b, err := os.ReadFile(exe)
		if err != nil {
			os.Exit(2)
		}
		i := strings.LastIndex(string(b), fixtureMarker)
		if i < 0 {
			os.Exit(2)
		}
		v := strings.TrimSpace(string(b[i+len(fixtureMarker):]))
		if !stable.MatchString(v) {
			os.Exit(2)
		}
		fmt.Println(v)
		os.Exit(0)
	}
	os.Exit(m.Run())
}
func fixtureBinary(t *testing.T, v string) []byte {
	t.Helper()
	if runtime.GOOS != "windows" {
		return []byte("#!/bin/sh\necho " + v + "\n")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	return append(b, []byte(fixtureMarker+v+"\n")...)
}
func fixtureVersion(b []byte) string {
	if i := strings.LastIndex(string(b), fixtureMarker); i >= 0 {
		return strings.TrimSpace(string(b[i+len(fixtureMarker):]))
	}
	for _, v := range []string{"1.0.0", "2.0.0", "9.0.0"} {
		if strings.Contains(string(b), "echo "+v+"\n") {
			return v
		}
	}
	return ""
}
