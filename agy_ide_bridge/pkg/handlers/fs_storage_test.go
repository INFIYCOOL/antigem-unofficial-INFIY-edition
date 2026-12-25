package handlers

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestStorageEndpoint(t *testing.T) {
	h, root := fsTestHandler(t)
	t.Setenv("USERPROFILE", filepath.Join(root, "home"))
	t.Setenv("PREFIX", "")
	t.Setenv("ANTIGEM_CHROOT", "")
	handler := h.StorageHandler()
	owner := fsCall(t, handler, "POST", "/", map[string]string{"op": "owner"})
	instance, ok := owner["instance"].(string)
	if !ok || instance == "" {
		t.Fatal(owner)
	}
	path := filepath.Join(root, "home", "a.txt")
	write(t, path, "example")
	data, _ := json.Marshal(map[string]string{"op": "scan", "instance": instance})
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest("POST", "/", bytes.NewReader(data)))
	dec := json.NewDecoder(rec.Body)
	var p, r map[string]any
	if dec.Decode(&p) != nil || p["progress"] == nil || dec.Decode(&r) != nil || r["report"] == nil || !rec.Flushed {
		t.Fatal(rec.Body.String())
	}
	listing := fsCall(t, h.FsBrowseHandler, "GET", "/", nil)
	if listing["storageInstance"] != instance {
		t.Fatal("listing owner mismatch")
	}
	replacement, _ := fsTestHandler(t)
	stale := fsCall(t, replacement.StorageHandler(), "POST", "/", map[string]string{"op": "scan", "instance": instance})
	if stale["_status"] != float64(409) {
		t.Fatal(stale)
	}
}

func TestStorageHostRecoveryProtocol(t *testing.T) {
	h, root := fsTestHandler(t)
	t.Setenv("USERPROFILE", filepath.Join(root, "home"))
	t.Setenv("PREFIX", "")
	t.Setenv("ANTIGEM_CHROOT", "")
	handler := h.StorageHandler()
	listing := fsCall(t, h.FsBrowseHandler, "GET", "/", nil)
	inst := listing["storageInstance"]
	call := func(op string, entries ...map[string]any) map[string]any {
		t.Helper()
		return fsCall(t, handler, "POST", "/", map[string]any{"op": op, "instance": inst, "actions": entries})
	}
	p := filepath.Join(root, "home", "a file ✨.txt")
	write(t, p, "contents")
	inspect := call("inspect", map[string]any{"Path": p})
	item := inspect["items"].([]any)[0].(map[string]any)
	// An old listing must not authorize a deletion on a restarted process.
	stale := fsCall(t, handler, "POST", "/", map[string]any{"op": "delete", "instance": "invalid", "actions": []any{item}})
	if stale["_status"] != float64(409) {
		t.Fatal(stale)
	}
	trash := call("trash", item)
	record := trash["records"].([]any)[0].(map[string]any)
	if record["Path"] != filepath.ToSlash(p) {
		t.Fatal(trash)
	}
	if rows := call("list")["records"].([]any); len(rows) != 1 {
		t.Fatal(rows)
	}
	if res := call("restore", map[string]any{"ID": record["ID"]}); res["failure"] != "" {
		t.Fatal(res)
	}
	if b, e := os.ReadFile(p); e != nil || string(b) != "contents" {
		t.Fatal("restore failed", e)
	}
}
