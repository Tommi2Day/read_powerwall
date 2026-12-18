package cmd

import (
	"bytes"
	"path/filepath"
	"testing"
)

func TestGetVersion(t *testing.T) {
	originalName, originalVersion, originalCommit, originalDate := Name, Version, Commit, Date
	t.Cleanup(func() {
		Name, Version, Commit, Date = originalName, originalVersion, originalCommit, originalDate
	})

	Name = "read_powerwall-test"
	Version = "1.2.3"
	Commit = "abcdef0"
	Date = "2026-12-17"

	const expected = "read_powerwall-test version 1.2.3 (abcdef0 - 2026-12-17)"
	if actual := GetVersion(false); actual != expected {
		t.Errorf("GetVersion() = %q, want %q", actual, expected)
	}
}

func TestVersionCommandDoesNotLoadConfig(t *testing.T) {
	command := newRootCmd()
	var output bytes.Buffer
	command.SetOut(&output)
	command.SetErr(&bytes.Buffer{})
	command.SetArgs([]string{testVersionCommand, testConfigFlag, filepath.Join(t.TempDir(), "missing.yml")})

	if err := command.Execute(); err != nil {
		t.Fatalf("execute version with missing config: %v", err)
	}
	if got, want := output.String(), GetVersion(false)+"\n"; got != want {
		t.Errorf("version output = %q, want %q", got, want)
	}
}

func TestVersionCommandHelp(t *testing.T) {
	command := newRootCmd()
	var output bytes.Buffer
	command.SetOut(&output)
	command.SetErr(&bytes.Buffer{})
	command.SetArgs([]string{testVersionCommand, testHelpFlag})

	if err := command.Execute(); err != nil {
		t.Fatalf("execute version help: %v", err)
	}
	if got := output.String(); !bytes.Contains([]byte(got), []byte("Print version information")) {
		t.Errorf("version help does not describe the command: %q", got)
	}
}
