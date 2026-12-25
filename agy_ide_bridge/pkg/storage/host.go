// Package storage implements the owning host's storage operations. It has no HTTP,
// Android or Device Link dependencies. Callers must authorize access before use.
package storage

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

var ErrDenied = errors.New("protected or unavailable location")
var ErrChanged = errors.New("storage changed")
var ErrConflict = errors.New("destination exists")

type Host struct {
	Home, Prefix, Projects, Workspace string
	Chroot                            bool
	once                              sync.Once
	instance                          string
	mu                                sync.Mutex
	active                            *run
	files                             sync.Mutex
}

type run struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (h *Host) Instance() string {
	h.once.Do(func() { h.instance = rand.Text() })
	return h.instance
}

// A newer request cancels the previous walk, including a queued request.
// Keep the chain intact until every directory handle has been released.
func (h *Host) begin(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	next := &run{cancel, make(chan struct{})}
	h.mu.Lock()
	old := h.active
	h.active = next
	h.mu.Unlock()
	if old != nil {
		old.cancel()
		<-old.done
	}
	return ctx, func() {
		cancel()
		h.mu.Lock()
		if h.active == next {
			h.active = nil
		}
		close(next.done)
		h.mu.Unlock()
	}
}

func (h *Host) Termux() bool {
	return filepath.Base(h.Home) == "home" && h.Prefix != "" && filepath.Clean(h.Prefix) == filepath.Join(filepath.Dir(h.Home), "usr")
}

func (h *Host) DefaultRoot() string {
	if h.Chroot {
		return "/"
	}
	if h.Termux() {
		return filepath.Dir(h.Home)
	}
	return h.Home
}

func within(root, path string) bool {
	if root == "" || !filepath.IsAbs(path) || !filepath.IsAbs(root) {
		return false
	}
	rel, e := filepath.Rel(root, path)
	return e == nil && (rel == "." || filepath.IsLocal(rel))
}

func protected(rel string) bool {
	first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	switch strings.ToLower(first) {
	case ".", ".ssh", ".gnupg", ".termux", ".config", ".antigem", ".antigem_bridge", ".aws", ".kube",
		".netrc", ".git-credentials", ".bashrc", ".profile", ".zshrc", ".codex", ".claude", ".gemini", ".antigem-recycle",
		"appdata", "library", "ntuser.dat":
		return true
	}
	return false
}

func (h *Host) writable(path string) bool {
	if !within(h.Home, path) || filepath.Dir(h.Home) == h.Home || h.Termux() {
		return false
	}
	rel, _ := filepath.Rel(h.Home, path)
	if protected(rel) || path == filepath.Join(h.Home, "projects") {
		return false
	}
	for _, p := range []string{h.Projects, h.Workspace} {
		if within(path, p) {
			return false
		}
	}
	return true
}

func (h *Host) private() string { return filepath.Join(h.Home, ".antigem_bridge", "storage") }

func (h *Host) allowed(path string) bool {
	if !filepath.IsAbs(path) || within(h.private(), path) {
		return false
	}
	if h.Chroot {
		for _, name := range []string{"proc", "sys", "dev", "run", "sdcard", "storage", "mnt", "media"} {
			if within("/"+name, path) {
				return false
			}
		}
		return true
	}
	if h.Termux() {
		if path == h.DefaultRoot() || within(h.Home, path) || within(h.Prefix, path) {
			return true
		}
		if runtime.GOOS != "android" || !within("/storage", path) {
			return false
		}
		parts := strings.Split(strings.TrimPrefix(path, "/storage/"), "/")
		if parts[0] == "emulated" {
			if len(parts) < 2 || parts[1] != "0" {
				return false
			}
			parts = parts[2:]
		} else if strings.Contains(parts[0], "-") {
			parts = parts[1:]
		} else {
			return false
		}
		if len(parts) > 0 && strings.EqualFold(parts[0], ".AntiGem-Recycle") {
			return false
		}
		return len(parts) < 2 || !strings.EqualFold(parts[0], "Android") || !(strings.EqualFold(parts[1], "data") || strings.EqualFold(parts[1], "obb"))
	}
	return within(h.Home, path) || within(h.Projects, path) || within(h.Workspace, path)
}

func cleanRoot(path string) bool {
	canonical, e := filepath.EvalSymlinks(path)
	return e == nil && canonical == path
}
