package storage

import (
	"container/heap"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type Item struct {
	Path                     string
	Bytes, Logical, Modified int64
	Directory, Writable      bool
	Inode, Version           string
	Change                   int64 `json:",omitempty"`
}

type Progress struct {
	Count, Bytes int64
	Path         string
	Groups       map[string]int64
}

type Report struct {
	Progress
	Logical                                     int64
	Skipped                                     int
	Grouped                                     map[string][]Item
	Children, Largest, Folders, Cleanup, Growth []Item
	Since, Delta                                int64
	Trend                                       []Sample
}

type ranking []Item

func (r ranking) Len() int           { return len(r) }
func (r ranking) Less(i, j int) bool { return r[i].Bytes < r[j].Bytes }
func (r ranking) Swap(i, j int)      { r[i], r[j] = r[j], r[i] }
func (r *ranking) Push(x any)        { *r = append(*r, x.(Item)) }
func (r *ranking) Pop() any          { i := len(*r) - 1; x := (*r)[i]; *r = (*r)[:i]; return x }
func (r *ranking) add(item Item, n int) {
	if len(*r) < n {
		heap.Push(r, item)
	} else if (*r)[0].Bytes < item.Bytes {
		(*r)[0] = item
		heap.Fix(r, 0)
	}
}
func (r ranking) sorted() []Item {
	sort.Slice(r, func(i, j int) bool {
		if r[i].Bytes == r[j].Bytes {
			return r[i].Path < r[j].Path
		}
		return r[i].Bytes > r[j].Bytes
	})
	return r
}

var categories = map[string]string{
	"node_modules": "DEPENDENCIES", ".venv": "DEPENDENCIES", "venv": "DEPENDENCIES", "vendor": "DEPENDENCIES",
	".cache": "CACHE", ".npm": "CACHE", ".pnpm-store": "CACHE", ".yarn": "CACHE", "__pycache__": "CACHE", ".gradle": "CACHE",
	"build": "BUILDS", "target": "BUILDS", "dist": "BUILDS", ".next": "BUILDS", ".cxx": "BUILDS",
	".claude": "AGENTS", ".codex": "AGENTS", ".gemini": "AGENTS", ".opencode": "AGENTS", ".ollama": "MODELS",
	"models": "MODELS", "checkpoints": "HISTORY", "sessions": "HISTORY",
}

func fileGroup(name, group string, media bool) string {
	if group == "PACKAGES" {
		return group
	}
	ext := strings.ToLower(filepath.Ext(name))
	if !media {
		switch ext {
		case ".gguf", ".onnx", ".safetensors", ".tflite":
			return "MODELS"
		}
		if group != "OTHER" {
			return group
		}
	}
	switch ext {
	case ".mp4", ".mov", ".mkv", ".mpeg", ".webm", ".avi", ".3gp", ".flv", ".wmv", ".m4v", ".mpg":
		return "VIDEO"
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".heic", ".heif", ".avif", ".tiff", ".tif", ".ico":
		return "IMAGE"
	case ".mp3", ".flac", ".wav", ".ogg", ".opus", ".aac", ".m4a", ".oga", ".amr", ".wma", ".mid", ".midi":
		return "AUDIO"
	case ".zip", ".gz", ".tar", ".tgz", ".7z", ".rar", ".bz2", ".xz", ".jar", ".aar", ".whl", ".zst":
		return "ARCHIVE"
	case ".pdf", ".txt", ".md", ".docx", ".doc", ".xls", ".xlsx", ".ppt", ".pptx", ".csv", ".epub", ".odt", ".rtf", ".ods", ".odp", ".log":
		return "DOCUMENT"
	case ".apk", ".apks", ".xapk":
		return "APPS"
	}
	return "OTHER"
}

type walker struct {
	*Report
	ctx                                 context.Context
	host                                *Host
	private                             string
	dev                                 uint64
	media                               bool
	mounts                              map[string]bool
	links                               map[uint64]bool
	top                                 map[string]*ranking
	largest, folders, children, cleanup ranking
	progress                            func(Progress) error
	next                                time.Time
}

func (w *walker) classify(path, parent string) string {
	if w.media || path == w.host.Home {
		return "OTHER"
	}
	if path == w.host.Prefix || (w.host.Chroot && path == "/usr") {
		return "PACKAGES"
	}
	if path == filepath.Join(w.host.Home, "projects") || path == w.host.Projects {
		return "PROJECTS"
	}
	if path == filepath.Join(w.host.Prefix, "tmp") || path == "/tmp" {
		return "TEMP"
	}
	if path == filepath.Join(w.host.Prefix, "var/cache") || path == "/var/cache" {
		return "CACHE"
	}
	if parent == "PACKAGES" || parent == "DEPENDENCIES" {
		return parent
	}
	if group := categories[filepath.Base(path)]; group != "" {
		return group
	}
	return parent
}

func (h *Host) Scan(parent context.Context, root string, progress func(Progress) error) (*Report, error) {
	ctx, end := h.begin(parent)
	defer end()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root = filepath.Clean(root)
	if !h.allowed(root) || !cleanRoot(root) {
		return nil, ErrDenied
	}
	mounts, e := mountPoints()
	if h.Chroot && (e != nil || nestedMount(mounts, "/", root)) {
		return nil, ErrDenied
	}
	info, e := os.Lstat(root)
	if e != nil || !info.IsDir() {
		return nil, ErrDenied
	}
	device, _, _, _ := identity(info, root)
	report := &Report{Progress: Progress{Groups: map[string]int64{}}, Grouped: map[string][]Item{}}
	w := &walker{ctx: ctx, host: h, Report: report, private: h.private(), dev: device, mounts: mounts, progress: progress,
		media: h.Termux() && !within(h.DefaultRoot(), root), links: map[uint64]bool{}, top: map[string]*ranking{}}
	group := "OTHER"
	var parents []string
	for path := root; filepath.Dir(path) != path; path = filepath.Dir(path) {
		parents = append(parents, path)
	}
	for i := len(parents) - 1; i >= 0; i-- {
		group = w.classify(parents[i], group)
	}
	if e = w.walk(root, info, 0, group, false); e != nil {
		return nil, e
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	report.Path = filepath.ToSlash(root)
	report.Children = w.children.sorted()
	report.Largest = w.largest.sorted()
	report.Folders = w.folders.sorted()
	report.Cleanup = w.cleanup.sorted()
	for name, rank := range w.top {
		report.Grouped[name] = rank.sorted()
	}
	if !h.Termux() {
		h.history(ctx, report)
	}
	return report, ctx.Err()
}

func (w *walker) walk(path string, original os.FileInfo, depth int, group string, suggested bool) error {
	if depth >= 160 {
		w.Skipped++
		return nil
	}
	dir, e := os.Open(path)
	if e != nil {
		if depth == 0 {
			return e
		}
		w.Skipped++
		return nil
	}
	defer dir.Close()
	current, e := dir.Stat()
	if e != nil || !os.SameFile(current, original) {
		return ErrChanged
	}
	// Some Android shared-storage providers enumerate the same root name twice.
	var rootNames map[string]bool
	if depth == 0 && w.media {
		rootNames = make(map[string]bool)
	}
	for {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		names, err := dir.Readdirnames(128)
		for _, name := range names {
			if e := w.ctx.Err(); e != nil {
				return e
			}
			if !utf8.ValidString(name) {
				w.Skipped++
				continue
			}
			if rootNames != nil && len(rootNames) < 4096 {
				if rootNames[name] {
					continue
				}
				rootNames[name] = true
			}
			child := filepath.Join(path, name)
			if w.mounts[child] || (depth == 0 && !w.host.allowed(child)) || child == w.private {
				continue
			}
			if w.media && (strings.EqualFold(name, "data") || strings.EqualFold(name, "obb")) && !w.host.allowed(child) {
				continue
			}
			fi, e := os.Lstat(child)
			if e != nil {
				w.Skipped++
				continue
			}
			if !fi.IsDir() && !fi.Mode().IsRegular() {
				continue
			}
			dev, ino, size, linked := identity(fi, child)
			if dev != w.dev {
				continue
			}
			if linked && !fi.IsDir() {
				if w.links[ino] {
					continue
				}
				w.links[ino] = true
			}
			w.Count++
			if w.progress != nil && w.Count%64 == 1 && time.Now().After(w.next) {
				w.next = time.Now().Add(220 * time.Millisecond)
				w.Path = filepath.ToSlash(child)
				if err := w.progress(w.Progress); err != nil {
					return err
				}
			}
			item := Item{Path: filepath.ToSlash(child), Directory: fi.IsDir(), Modified: fi.ModTime().Unix()}
			candidate := false
			before, apparent := w.Bytes, w.Logical
			var rank *ranking
			if fi.IsDir() {
				switch name {
				case "node_modules", "__pycache__", ".next", ".cxx", ".cache", ".npm", ".pnpm-store":
					candidate = !suggested && !w.media && (w.host.writable(child) || w.host.Termux() && within(w.host.Home, child))
				}
				if e := w.walk(child, fi, depth+1, w.classify(child, group), suggested || candidate); e != nil {
					return e
				}
				rank = &w.folders
			} else {
				category := fileGroup(name, group, w.media)
				w.Bytes += size
				w.Logical += fi.Size()
				w.Groups[category] += size
				rank = w.top[category]
				if rank == nil {
					rank = &ranking{}
					w.top[category] = rank
				}
				if depth > 0 && len(*rank) >= 120 && (*rank)[0].Bytes >= size && len(w.largest) >= 250 && w.largest[0].Bytes >= size {
					continue
				}
			}
			item.Bytes = w.Bytes - before
			if fi.IsDir() && depth > 0 && !candidate && len(w.folders) >= 250 && w.folders[0].Bytes >= item.Bytes {
				continue
			}
			item.Logical = w.Logical - apparent
			item.Inode = fmt.Sprint(ino)
			item.Version = version(fi, dev, ino)
			item.Writable = w.host.writable(child)
			if fi.IsDir() {
				rank.add(item, 250)
			} else {
				rank.add(item, 120)
				w.largest.add(item, 250)
			}
			if candidate && item.Bytes > 0 {
				w.cleanup.add(item, 150)
			}
			if depth == 0 {
				w.children.add(item, 500)
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			if depth == 0 {
				return err
			}
			w.Skipped++
			return nil
		}
	}
}

func version(fi os.FileInfo, dev, ino uint64) string {
	return fmt.Sprintf("%d.%d.%d.%d.%d", dev, ino, fi.ModTime().UnixNano(), fi.Size(), fi.Mode())
}
