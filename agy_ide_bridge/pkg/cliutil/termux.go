package cliutil

import (
	"os"
	"path/filepath"
)

// InstallTermuxPackages runs an unattended install through the agent's job logger.
func InstallTermuxPackages(prefix string, run func(bin string, args ...string) error, packages ...string) error {
	bin := filepath.Join(prefix, "bin", "pkg")
	if _, err := os.Stat(bin); err != nil {
		bin = filepath.Join(prefix, "bin", "apt-get")
		if err := run(bin, "update"); err != nil {
			return err
		}
	}
	// APT's -y leaves dpkg conffile prompts unanswered. Match bootstrap's
	// policy: take the default, keeping the current file if there is no default.
	args := []string{"install", "-y",
		"-o", "Dpkg::Options::=--force-confdef",
		"-o", "Dpkg::Options::=--force-confold",
	}
	return run(bin, append(args, packages...)...)
}
