package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"gemini-server/pkg/storage"
)

// One owner per Files mux, never a gateway to an arbitrary machine or Link peer.
func (h *Handler) fileStorage() *storage.Host {
	h.storageOnce.Do(func() {
		h.storageHost = &storage.Host{Home: fsHome(h), Prefix: os.Getenv("PREFIX"), Chroot: os.Getenv("ANTIGEM_CHROOT") == "1",
			Projects: h.Cfg.ProjectsBaseDir, Workspace: h.Cfg.WorkspaceDir}
	})
	return h.storageHost
}

func (h *Handler) StorageHandler() http.HandlerFunc {
	host := h.fileStorage()
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fsFail(w, 405, "POST required")
			return
		}
		var req struct {
			Op, Instance, Path string
			Actions            []storage.Action
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req) != nil || len(req.Actions) > 2048 {
			fsFail(w, 400, "invalid request")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if req.Op == "owner" {
			writeJSON(w, 200, map[string]any{"instance": host.Instance(), "root": filepath.ToSlash(host.DefaultRoot()),
				"home": filepath.ToSlash(host.Home), "chroot": host.Chroot, "termux": host.Termux(), "os": runtime.GOOS})
			return
		}
		if req.Instance != host.Instance() {
			fsFail(w, 409, "changed")
			return
		}
		ctx := r.Context()
		switch req.Op {
		case "scan":
			path := filepath.FromSlash(req.Path)
			if path == "" {
				path = host.DefaultRoot()
			}
			w.Header().Set("Content-Type", "application/x-ndjson")
			encode := json.NewEncoder(w)
			controller := http.NewResponseController(w)
			report, e := host.Scan(ctx, path, func(p storage.Progress) error {
				// A stalled peer cannot keep every subsequent scan queued.
				_ = controller.SetWriteDeadline(time.Now().Add(15 * time.Second))
				defer controller.SetWriteDeadline(time.Time{})
				if err := encode.Encode(map[string]any{"progress": p}); err != nil {
					return err
				}
				return controller.Flush()
			})
			if e != nil {
				encode.Encode(map[string]string{"error": storageError(e)})
				return
			}
			_, free := fsDiskSpace(path)
			encode.Encode(map[string]any{"report": report, "free": free})
		case "inspect":
			var rows []storage.Item
			for _, a := range req.Actions {
				if ctx.Err() != nil {
					return
				}
				item, e := host.Inspect(a.Path)
				if e != nil || fsProtected(h, filepath.FromSlash(a.Path)) {
					fsFail(w, 403, "blocked")
					return
				}
				rows = append(rows, item)
			}
			writeJSON(w, 200, map[string]any{"items": rows})
		case "list":
			records, e := host.List(ctx)
			if e != nil {
				fsFail(w, 403, storageError(e))
				return
			}
			writeJSON(w, 200, map[string]any{"records": records})
		case "trash", "delete", "restore", "purge":
			for _, a := range req.Actions {
				if (req.Op == "trash" || req.Op == "delete") && fsProtected(h, filepath.FromSlash(a.Path)) {
					fsFail(w, 403, "blocked")
					return
				}
			}
			records, failed, e := host.Apply(ctx, req.Op, req.Actions)
			writeJSON(w, 200, map[string]any{"records": records, "failed": failed, "failure": storageError(e)})
		default:
			fsFail(w, 400, "unknown operation")
		}
	}
}

func storageError(e error) string {
	switch {
	case e == nil:
		return ""
	case errors.Is(e, storage.ErrChanged):
		return "changed"
	case errors.Is(e, storage.ErrConflict):
		return "conflict"
	default:
		return "blocked"
	}
}
