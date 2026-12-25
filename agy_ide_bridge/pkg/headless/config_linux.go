//go:build linux && !android

// Package headless composes the Linux service in the existing bridge.
// No desktop bootstrap, inherited owner, discovery or application settings.
package headless

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gemini-server/pkg/config"
	"gemini-server/pkg/devicelink"
	"golang.org/x/sys/unix"
)

func within(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+"/")
}

func directory(path string, write bool) bool {
	if path == "/" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return false
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return false
	}
	mode := uint32(unix.R_OK | unix.X_OK)
	if write {
		mode |= unix.W_OK
	}
	return unix.Access(path, mode) == nil
}

func settings(o devicelink.Options) (*config.Config, error) {
	home, err := os.UserHomeDir()
	if err != nil || os.Geteuid() == 0 || !directory(home, true) {
		return nil, errors.New("unprivileged account and writable absolute HOME required")
	}
	fi, err := os.Stat(home)
	if err != nil || int(fi.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() || fi.Mode().Perm()&0022 != 0 {
		return nil, errors.New("check HOME ownership and permissions")
	}
	protected := []string{o.State, filepath.Join(home, ".antigem_bridge")}
	if o.Identity != "" {
		protected = append(protected, o.Identity)
	}
	for i, dir := range protected {
		if within(home, dir) {
			return nil, errors.New("separate private directories required")
		}
		for _, other := range protected[:i] {
			if within(dir, other) || within(other, dir) {
				return nil, errors.New("overlapping private directories")
			}
		}
	}
	if o.Identity != "" && (!directory(o.State, true) || !directory(o.Identity, true)) {
		return nil, errors.New("private state and key directories must already exist and be writable")
	}
	for _, name := range []string{".antigem", ".gemini", ".config", ".ssh", ".claude", ".codex", ".local"} {
		protected = append(protected, filepath.Join(home, name))
	}
	workspace := ""
	for _, root := range o.Server.Roots {
		if !directory(root.Path, root.Write) || within(home, root.Path) {
			return nil, errors.New("workspace requires a canonical accessible directory")
		}
		for _, other := range protected {
			if within(root.Path, other) || within(other, root.Path) {
				return nil, errors.New("workspace overlaps private storage or another root")
			}
		}
		protected = append(protected, root.Path)
		if workspace == "" && root.Write {
			workspace = root.Path
		}
	}
	if len(o.Agents) > 0 && workspace == "" {
		return nil, errors.New("selected agents require a writable workspace")
	}
	// Deliberately bypass LoadConfig's fallback to cwd, WORKSPACE_DIR and
	// project discovery. Only explicit roots are eligible for linked work.
	return &config.Config{HomeDir: home, WorkspaceDir: workspace, ProjectsBaseDir: workspace,
		AppDataDir: filepath.Join(home, ".gemini", "antigravity-cli"), Bind: o.Server.Bind, Port: o.Server.Port}, nil
}

func location(s devicelink.ServerOptions) (*time.Location, error) {
	offset, name := s.Offset, s.Zone
	if offset == "" && name == "" {
		offset, name = os.Getenv("TZ_OFFSET"), os.Getenv("TZ")
	}
	invalid := errors.New("invalid or ambiguous timezone")
	if offset != "" {
		seconds, err := strconv.Atoi(offset)
		if err != nil || seconds < -14*3600 || seconds > 14*3600 || name != "" {
			return nil, invalid
		}
		return time.FixedZone("Local", seconds), nil
	}
	if name == "" {
		return time.UTC, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil || name == "Local" {
		return nil, invalid
	}
	return loc, nil
}
