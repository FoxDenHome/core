package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FoxDenHome/core/backupmgr/restic"
)

// Its repositories' URIs are the exit codes of "restic backup"; unlock always fails.
func testConfig(t *testing.T, codes ...string) (*restic.Config, func() []string) {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\n[ \"$1\" = unlock ] && exit 1\necho \"$RESTIC_REPOSITORY\" >> '" + calls + "'\nexit \"$RESTIC_REPOSITORY\"\n"
	if err := os.WriteFile(filepath.Join(dir, "restic"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	repos := make([]string, 0, len(codes))
	for _, code := range codes {
		repos = append(repos, `"repo`+code+`": {"uri": "`+code+`", "password": "x"}`)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"args": {}, "repos": {`+strings.Join(repos, ",")+`}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := restic.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	return config, func() []string {
		data, err := os.ReadFile(calls)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(data))
	}
}

func backup(_ string, repo *restic.Repo) error { return repo.Backup() }

func TestResult(t *testing.T) {
	for _, test := range []struct {
		name   string
		target string
		codes  []string
		ok     bool
		calls  int
	}{
		{"all saved", "*", []string{"0"}, true, 1},
		{"saved without some files", "*", []string{"0", "3"}, true, 2},
		{"one failed, all get their turn", "*", []string{"0", "1", "3", "10"}, false, 4},
		{"only the one that works", "repo0", []string{"0", "1"}, true, 1},
		{"only the one that fails", "repo1", []string{"0", "1"}, false, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			config, calls := testConfig(t, test.codes...)
			if ok := forTargetRepo(true, true, test.target, config, backup); ok != test.ok {
				t.Errorf("got %v, want %v", ok, test.ok)
			}
			if got := calls(); len(got) != test.calls {
				t.Errorf("backed up to %v, want %d", got, test.calls)
			}
		})
	}
}
