package cliutil

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestInstallTermuxPackagesConffileOptions(t *testing.T) {
	for _, tool := range []string{"pkg", "apt-get"} {
		t.Run(tool, func(t *testing.T) {
			prefix := t.TempDir()
			bin := filepath.Join(prefix, "bin", tool)
			if err := os.Mkdir(filepath.Dir(bin), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(bin, nil, 0o755); err != nil {
				t.Fatal(err)
			}

			var got, want [][]string
			run := func(path string, args ...string) error {
				got = append(got, append([]string{path}, args...))
				return nil
			}
			if err := InstallTermuxPackages(prefix, run, "openssl", "codex"); err != nil {
				t.Fatal(err)
			}
			if tool == "apt-get" {
				want = append(want, []string{bin, "update"})
			}
			want = append(want, []string{bin, "install", "-y",
				"-o", "Dpkg::Options::=--force-confdef",
				"-o", "Dpkg::Options::=--force-confold",
				"openssl", "codex",
			})
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("commands = %q, want %q", got, want)
			}
		})
	}
}

func TestInstallTermuxPackagesStopsOnUpdateError(t *testing.T) {
	updateErr := errors.New("update failed")
	calls := 0
	err := InstallTermuxPackages(t.TempDir(), func(bin string, args ...string) error {
		calls++
		return updateErr
	}, "nodejs", "ripgrep", "pnpm")
	if !errors.Is(err, updateErr) || calls != 1 {
		t.Fatalf("got %d calls and error %v, want only the failed update", calls, err)
	}
}
