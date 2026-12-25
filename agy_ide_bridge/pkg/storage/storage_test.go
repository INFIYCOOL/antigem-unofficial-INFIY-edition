package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func put(t *testing.T, path string, n int) {
	t.Helper()
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, make([]byte, n), 0600); e != nil {
		t.Fatal(e)
	}
}

func TestStorageScanAndHistory(t *testing.T) {
	home := t.TempDir()
	h := Host{Home: home}
	path := filepath.Join(home, "projects", "example", "node_modules", "lib.js")
	put(t, path, 100)
	put(t, filepath.Join(home, "photo.jpg"), 80)
	put(t, filepath.Join(home, "movie.mp4"), 120)
	if e := os.Link(path, filepath.Join(filepath.Dir(path), "duplicate")); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(home, filepath.Join(home, "loop")); e != nil {
		t.Fatal(e)
	}
	r, e := h.Scan(t.Context(), home, nil)
	if e != nil || r.Logical != 300 || len(r.Largest) != 3 || len(r.Cleanup) != 1 || len(r.Grouped["VIDEO"]) != 1 || r.Skipped != 0 {
		t.Fatalf("%+v: %v", r, e)
	}
	put(t, path, 50000)
	r, e = h.Scan(t.Context(), home, nil)
	if e != nil || r.Logical != 50200 || r.Delta <= 0 || len(r.Trend) != 2 || len(r.Growth) == 0 {
		t.Fatalf("%+v: %v", r, e)
	}
	if _, e = h.Scan(t.Context(), filepath.Dir(home), nil); !errors.Is(e, ErrDenied) {
		t.Fatal("escaped scope")
	}
}

func TestStorageTermuxRoots(t *testing.T) {
	base := t.TempDir()
	h := Host{Home: filepath.Join(base, "home"), Prefix: filepath.Join(base, "usr")}
	put(t, filepath.Join(h.Home, "projects", "main.kt"), 8)
	put(t, filepath.Join(h.Prefix, "bin", "sh"), 20)
	put(t, filepath.Join(base, "preferences"), 33)
	r, e := h.Scan(t.Context(), base, nil)
	if e != nil || r.Logical != 28 || len(r.Grouped["PACKAGES"]) != 1 {
		t.Fatalf("%+v: %v", r, e)
	}
}

func TestStorageChrootIsolation(t *testing.T) {
	home := t.TempDir()
	h := Host{Home: home, Chroot: true}
	for _, root := range []string{"/proc/self", "/sys", "/dev", "/sdcard", "/storage/emulated/0", "/mnt", "/run"} {
		if h.allowed(root) {
			t.Fatal(root)
		}
	}
	if !h.allowed("/usr") || h.writable("/usr/bin/sh") || h.writable("/etc/passwd") {
		t.Fatal("system policy")
	}
	file := filepath.Join(home, "docs", "readme")
	if h.safeTarget(file, map[string]bool{filepath.Dir(file): true}) || h.safeTarget(filepath.Dir(file), map[string]bool{file: true}) {
		t.Fatal("bind mount crossed")
	}
	if !nestedMount(map[string]bool{"/home/user/photos": true}, "/", "/home/user/photos/a") {
		t.Fatal("bind ancestor missed")
	}
}

func TestStorageBin(t *testing.T) {
	home := t.TempDir()
	h := Host{Home: home}
	p := filepath.Join(home, "file")
	put(t, p, 2)
	item, e := h.Inspect(p)
	if e != nil {
		t.Fatal(e)
	}
	a := Action{Path: item.Path, Version: item.Version}
	put(t, p, 3)
	if _, _, e = h.Apply(t.Context(), "delete", []Action{a}); !errors.Is(e, ErrChanged) {
		t.Fatal("stale selection")
	}
	item, _ = h.Inspect(p)
	a.Version = item.Version
	moved, _, e := h.Apply(t.Context(), "trash", []Action{a})
	if e != nil || len(moved) != 1 {
		t.Fatal(e)
	}
	if _, e = os.Stat(p); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("source retained")
	}
	other := Host{Home: home}
	records, e := other.List(t.Context())
	if e != nil || len(records) != 1 || records[0] != moved[0] {
		t.Fatalf("%v %v", records, e)
	}
	put(t, p, 9)
	restore := Action{ID: records[0].ID}
	if _, _, e = other.Apply(t.Context(), "restore", []Action{restore}); !errors.Is(e, ErrConflict) {
		t.Fatal("overwrite")
	}
	restore.Destination = filepath.Join(home, "elsewhere")
	if e = os.Mkdir(restore.Destination, 0700); e != nil {
		t.Fatal(e)
	}
	if _, _, e = other.Apply(t.Context(), "restore", []Action{restore}); e != nil {
		t.Fatal(e)
	}
	if fi, e := os.Stat(filepath.Join(restore.Destination, "file")); e != nil || fi.Size() != 3 {
		t.Fatal(e)
	}
	if fi, e := os.Stat(p); e != nil || fi.Size() != 9 {
		t.Fatal("conflict file replaced")
	}
	item, _ = other.Inspect(p)
	moved, _, e = other.Apply(t.Context(), "trash", []Action{{Path: item.Path, Version: item.Version}})
	if e != nil || len(moved) != 1 {
		t.Fatal(e)
	}
	if _, _, e = other.Apply(t.Context(), "purge", []Action{{ID: moved[0].ID}}); e != nil {
		t.Fatal(e)
	}
	if rows, e := other.List(t.Context()); e != nil || len(rows) != 0 {
		t.Fatal(rows, e)
	}
}

func TestStorageProtectedAndLinked(t *testing.T) {
	home := t.TempDir()
	h := Host{Home: home, Projects: filepath.Join(home, "projects")}
	outside := t.TempDir()
	put(t, filepath.Join(outside, "photo"), 5)
	if e := os.Symlink(outside, filepath.Join(home, "link")); e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{home, h.Projects, filepath.Join(home, ".ssh", "key"), filepath.Join(home, "link", "photo"), filepath.Join(outside, "photo"), filepath.Join(home, ".antigem_bridge", "storage")} {
		if _, e := h.Inspect(p); e == nil {
			t.Fatal(p)
		}
	}
}

func TestStorageCancelAndReplace(t *testing.T) {
	h := Host{Home: t.TempDir()}
	put(t, filepath.Join(h.Home, "file"), 5)
	first, finish := h.begin(t.Context())
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, e := h.Scan(t.Context(), h.Home, func(Progress) error { close(started); return nil })
		done <- e
	}()
	select {
	case <-first.Done():
	case <-time.After(time.Second):
		t.Fatal("did not cancel prior scan")
	}
	select {
	case <-started:
		t.Fatal("walk overlapped")
	default:
	}
	finish()
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	_, e := h.Scan(ctx, h.Home, func(Progress) error { cancel(); return nil })
	if !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
