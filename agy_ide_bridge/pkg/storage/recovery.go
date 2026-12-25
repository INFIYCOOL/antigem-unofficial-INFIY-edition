package storage

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const store = ".antigem_bridge/storage"

type Sample struct{ Time, Bytes int64 }
type baseline struct {
	Root  string
	Trend []Sample
	Sizes map[string]int64
}

// Keep private records in the owner's home. Reject aliased state directories.
func (h *Host) state() (*os.Root, error) {
	if !cleanRoot(h.Home) || filepath.Dir(h.Home) == h.Home {
		return nil, ErrDenied
	}
	r, e := os.OpenRoot(h.Home)
	if e != nil {
		return nil, e
	}
	for _, dir := range []string{".antigem_bridge", store} {
		if e = r.Mkdir(dir, 0700); e != nil && !errors.Is(e, os.ErrExist) {
			r.Close()
			return nil, e
		}
		info, err := r.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			r.Close()
			return nil, ErrDenied
		}
	}
	return r, nil
}

func (h *Host) history(ctx context.Context, report *Report) {
	h.files.Lock()
	defer h.files.Unlock()
	if ctx.Err() != nil {
		return
	}
	root, e := h.state()
	if e != nil {
		return
	}
	defer root.Close()
	key := fmt.Sprintf("%s/scan-%x", store, sha256.Sum256([]byte(report.Path)))
	var old baseline
	if data, e := root.ReadFile(key); e == nil && json.Unmarshal(data, &old) == nil && old.Root == report.Path {
		report.Trend = old.Trend
	}
	if report.Skipped != 0 {
		return
	}
	if n := len(report.Trend); n > 0 {
		last := report.Trend[n-1]
		report.Since = last.Time
		report.Delta = report.Bytes - last.Bytes
	}
	report.Trend = append(report.Trend, Sample{time.Now().UnixMilli(), report.Bytes})
	if n := len(report.Trend); n > 8 {
		report.Trend = report.Trend[n-8:]
	}
	sizes := map[string]int64{}
	for _, list := range [][]Item{report.Children, report.Folders} {
		for _, item := range list {
			if _, seen := sizes[item.Path]; seen {
				continue
			}
			sizes[item.Path] = item.Bytes
			if n, ok := old.Sizes[item.Path]; ok && n < item.Bytes {
				item.Change = item.Bytes - n
				report.Growth = append(report.Growth, item)
			}
		}
	}
	sort.Slice(report.Growth, func(i, j int) bool { return report.Growth[i].Change > report.Growth[j].Change })
	data, e := json.Marshal(baseline{report.Path, report.Trend, sizes})
	if e != nil || ctx.Err() != nil {
		return
	}
	temp := key + "-" + rand.Text()
	if e = root.WriteFile(temp, data, 0600); e != nil {
		return
	}
	if ctx.Err() != nil || root.Rename(temp, key) != nil {
		root.Remove(temp)
		return
	}
	dir, e := root.Open(store)
	if e != nil {
		return
	}
	defer dir.Close()
	rows, _ := dir.Readdir(-1)
	sort.Slice(rows, func(i, j int) bool { return rows[i].ModTime().After(rows[j].ModTime()) })
	n := 0
	for _, fi := range rows {
		if fi.Mode().IsRegular() && strings.HasPrefix(fi.Name(), "scan-") {
			n++
			if n > 16 {
				root.Remove(filepath.Join(store, fi.Name()))
			}
		}
	}
}

type Record struct {
	ID, Path    string
	Time, Bytes int64
	Directory   bool
}

type Action struct {
	Path, Version, ID, Destination string
	Bytes                          int64
}

func entry(id string) string { return filepath.Join(store, "trash-"+id) }

func (h *Host) record(root *os.Root, id string) (Record, error) {
	var rec Record
	if len(id) < 16 || len(id) > 64 || strings.ContainsAny(id, "/\\:.") {
		return rec, ErrDenied
	}
	data, e := root.ReadFile(entry(id) + ".json")
	if e != nil || json.Unmarshal(data, &rec) != nil || rec.ID != id || !h.writable(filepath.FromSlash(rec.Path)) {
		return rec, ErrChanged
	}
	info, e := root.Lstat(entry(id))
	if e != nil || info.IsDir() != rec.Directory || info.Mode()&os.ModeSymlink != 0 {
		return rec, ErrChanged
	}
	return rec, nil
}

func (h *Host) List(ctx context.Context) ([]Record, error) {
	h.files.Lock()
	defer h.files.Unlock()
	r, e := h.state()
	if e != nil {
		return nil, e
	}
	defer r.Close()
	dir, e := r.Open(store)
	if e != nil {
		return nil, e
	}
	defer dir.Close()
	names, e := dir.Readdirnames(-1)
	if e != nil {
		return nil, e
	}
	var result []Record
	for _, name := range names {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !strings.HasPrefix(name, "trash-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(name, "trash-"), ".json")
		if rec, e := h.record(r, id); e == nil {
			result = append(result, rec)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Time > result[j].Time })
	return result, nil
}

// An ordinary Files request and an analyzer request both validate against
// the owning host. Never interpret a client-supplied size as a file identity.
func (h *Host) Inspect(path string) (Item, error) {
	path = filepath.FromSlash(path)
	if !h.writable(path) || filepath.Clean(path) != path || !cleanRoot(filepath.Dir(path)) {
		return Item{}, ErrDenied
	}
	info, e := os.Lstat(path)
	if e != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
		return Item{}, ErrDenied
	}
	dev, ino, size, _ := identity(info, path)
	if info.IsDir() {
		size = -1
	}
	return Item{Path: filepath.ToSlash(path), Directory: info.IsDir(), Bytes: size, Logical: info.Size(), Modified: info.ModTime().Unix(), Writable: true, Version: version(info, dev, ino)}, nil
}

func (h *Host) Apply(ctx context.Context, op string, actions []Action) ([]Record, []int, error) {
	h.files.Lock()
	defer h.files.Unlock()
	if h.Termux() {
		return nil, nil, ErrDenied
	}
	root, e := h.state()
	if e != nil {
		return nil, nil, e
	}
	defer root.Close()
	mounts, e := mountPoints()
	if h.Chroot && e != nil {
		return nil, nil, ErrDenied
	}
	var done []Record
	var failed []int
	var first error
	for i, a := range actions {
		if ctx.Err() != nil {
			return done, failed, ctx.Err()
		}
		rec, e := h.apply(root, op, a, mounts)
		if e != nil {
			failed = append(failed, i)
			if first == nil {
				first = e
			}
		} else {
			done = append(done, rec)
		}
	}
	return done, failed, first
}

func (h *Host) safeTarget(path string, mounts map[string]bool) bool {
	if !h.writable(path) || filepath.Clean(path) != path || !cleanRoot(filepath.Dir(path)) {
		return false
	}
	for mount := range mounts {
		if within(path, mount) || mount != h.Home && within(h.Home, mount) && within(mount, path) {
			return false
		}
	}
	return true
}

func (h *Host) apply(r *os.Root, op string, a Action, mounts map[string]bool) (Record, error) {
	var rec Record
	switch op {
	case "trash", "delete":
		path := filepath.FromSlash(a.Path)
		if !h.safeTarget(path, mounts) {
			return rec, ErrDenied
		}
		item, e := h.Inspect(path)
		if e != nil || item.Version != a.Version {
			return rec, ErrChanged
		}
		rel, _ := filepath.Rel(h.Home, path)
		rec = Record{rand.Text(), item.Path, time.Now().UnixMilli(), item.Bytes, item.Directory}
		if item.Directory {
			rec.Bytes = a.Bytes
		}
		if op == "delete" {
			return rec, r.RemoveAll(rel)
		}
		data, e := json.Marshal(rec)
		if e != nil {
			return rec, e
		}
		meta := entry(rec.ID) + ".json"
		if e = r.WriteFile(meta, data, 0600); e != nil {
			return rec, e
		}
		if e = r.Rename(rel, entry(rec.ID)); e != nil {
			r.Remove(meta)
			return rec, e
		}
		return rec, nil
	case "restore", "purge":
		rec, e := h.record(r, a.ID)
		if e != nil {
			return rec, e
		}
		src := entry(rec.ID)
		if op == "restore" {
			path := filepath.FromSlash(rec.Path)
			if a.Destination != "" {
				path = filepath.Join(filepath.FromSlash(a.Destination), filepath.Base(path))
			}
			if !h.safeTarget(path, mounts) {
				return rec, ErrDenied
			}
			rel, _ := filepath.Rel(h.Home, path)
			if _, e := r.Lstat(rel); !errors.Is(e, os.ErrNotExist) {
				return rec, ErrConflict
			}
			if e = r.Rename(src, rel); e != nil {
				return rec, e
			}
		} else {
			for mount := range mounts {
				if within(filepath.Join(h.Home, src), mount) {
					return rec, ErrDenied
				}
			}
			if e = r.RemoveAll(src); e != nil {
				return rec, e
			}
		}
		r.Remove(src + ".json")
		return rec, nil
	}
	return rec, ErrDenied
}
