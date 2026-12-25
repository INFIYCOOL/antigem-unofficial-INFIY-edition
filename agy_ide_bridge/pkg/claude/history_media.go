package claude

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// maxInlineMediaBytes caps the pictures saved from chat histories (the inline-* files). When the bridge starts, the
// oldest go until the rest fit. They are only copies of what the transcripts hold and are saved again the next time a
// chat showing them is read; the files the user sent (prompt attachments) are never counted or removed.
var maxInlineMediaBytes int64 = 256 << 20

// trimInlineMedia keeps the saved history pictures under maxInlineMediaBytes and removes writes a crash left
// unfinished. Once, when the bridge starts (no chat is being shown then), off the request path.
func (m *Manager) trimInlineMedia() {
	type saved struct {
		path string
		size int64
		mod  time.Time
	}
	var files []saved
	var total int64
	_ = filepath.WalkDir(m.attachmentsRoot(), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".inline-") && strings.HasSuffix(name, ".tmp") {
			// left by a crash (a write going on right now is newer: it is not touched)
			if info, err := d.Info(); err == nil && time.Since(info.ModTime()) > 10*time.Minute {
				_ = os.Remove(p)
			}
			return nil
		}
		if !strings.HasPrefix(name, "inline-") {
			return nil
		}
		if info, err := d.Info(); err == nil {
			files = append(files, saved{p, info.Size(), info.ModTime()})
			total += info.Size()
		}
		return nil
	})
	if total <= maxInlineMediaBytes {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for _, f := range files {
		if total <= maxInlineMediaBytes {
			break
		}
		if os.Remove(f.path) == nil {
			total -= f.size
		}
	}
}

// A transcript keeps every picture as base64: images pasted into prompts, screenshots and image reads inside tool
// results (and the same image again in toolUseResult). An app asking for /history with media=refs gets the entries
// without that data, so a long chat full of screenshots stays small to send and to parse:
//
//   - an image or document in a prompt is saved once under the chat's attachments folder and its source becomes
//     {"type":"path","media_type":…,"path":…}: the app shows it through /attachments/raw like any attachment;
//   - an image inside a tool result (an image Read, a screenshot) is saved the same way, so the tool's card can show
//     it; one that can't be saved becomes {"type":"omitted","media_type":…} (the app shows those as "[image]");
//   - inline data in toolUseResult (an image Read's file.base64, base64 blocks of MCP results) is dropped (the app
//     never reads it).
//
// A subagent's history ("agent-<id>") saves its pictures in a folder of its own inside its parent chat's attachments
// folder (see inlineMediaDir), so deleting the subagent or the chat that ran it deletes them too.
//
// Without media=refs the entries are sent exactly as stored.

var base64Marker = []byte(`"base64"`)

// historyWithMediaRefs is raw without its inline media (see above); raw itself when it has none or can't be read.
func (m *Manager) historyWithMediaRefs(chatID string, raw []byte) []byte {
	if !bytes.Contains(raw, base64Marker) {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // numbers go back exactly as they were
	var entry map[string]interface{}
	if dec.Decode(&entry) != nil {
		return raw
	}
	changed := false
	isUser := entry["type"] == "user"
	if msg, ok := entry["message"].(map[string]interface{}); ok {
		if content, ok := msg["content"].([]interface{}); ok {
			for _, c := range content {
				block, ok := c.(map[string]interface{})
				if !ok {
					continue
				}
				switch block["type"] {
				case "image", "document":
					if isUser && m.saveInlineMedia(chatID, block) {
						changed = true
					}
				case "tool_result":
					if inner, ok := block["content"].([]interface{}); ok {
						for _, ic := range inner {
							ib, ok := ic.(map[string]interface{})
							if !ok {
								continue
							}
							if isUser && ib["type"] == "image" && m.saveInlineMedia(chatID, ib) {
								changed = true
							} else if dropBase64Source(ib) {
								changed = true
							}
						}
					}
				}
			}
		}
	}
	for _, key := range []string{"toolUseResult", "tool_use_result"} {
		if tur, ok := entry[key]; ok && scrubBase64(tur) {
			changed = true
		}
	}
	if !changed {
		return raw
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(entry) != nil {
		return raw
	}
	return bytes.TrimRight(out.Bytes(), "\n")
}

// dropBase64Source replaces a tool result image's data with a marker; false when it has no inline data.
func dropBase64Source(block map[string]interface{}) bool {
	src, ok := block["source"].(map[string]interface{})
	if !ok || src["type"] != "base64" {
		return false
	}
	block["source"] = map[string]interface{}{"type": "omitted", "media_type": src["media_type"]}
	return true
}

// scrubBase64 drops inline file data from a tool's structured result: a "base64" field, or the data of a
// {"type":"base64","data":…} block. True when something was dropped.
func scrubBase64(v interface{}) bool {
	changed := false
	switch t := v.(type) {
	case map[string]interface{}:
		if _, ok := t["base64"].(string); ok {
			delete(t, "base64")
			changed = true
		}
		if t["type"] == "base64" {
			if _, ok := t["data"].(string); ok {
				delete(t, "data")
				t["type"] = "omitted"
				changed = true
			}
		}
		for _, c := range t {
			if scrubBase64(c) {
				changed = true
			}
		}
	case []interface{}:
		for _, c := range t {
			if scrubBase64(c) {
				changed = true
			}
		}
	}
	return changed
}

// saveInlineMedia saves a prompt's (or a tool result's) inline image or document as a file of the chat and points its
// source at it.
func (m *Manager) saveInlineMedia(chatID string, block map[string]interface{}) bool {
	src, ok := block["source"].(map[string]interface{})
	if !ok || src["type"] != "base64" {
		return false
	}
	data, _ := src["data"].(string)
	mediaType, _ := src["media_type"].(string)
	if data == "" {
		return false
	}
	dir := m.inlineMediaDir(chatID)
	if dir == "" {
		return false
	}
	path, err := m.storeInlineMedia(dir, data, mediaType)
	if err != nil {
		return false
	}
	block["source"] = map[string]interface{}{"type": "path", "media_type": mediaType, "path": path}
	return true
}

// inlineMediaDir is the folder the pictures of a chat's history are saved in: the chat's attachments folder, or for a
// subagent ("agent-<id>") the folder <parent chat's attachments>/agent-<id>, which goes when the subagent or its chat
// is deleted (deleteSubagent, removeAttachments). "" for an id that is neither.
func (m *Manager) inlineMediaDir(chatID string) string {
	if sessionIDRe.MatchString(chatID) {
		return filepath.Join(m.attachmentsRoot(), chatID)
	}
	if parent := m.subagentParent(chatID); parent != "" {
		return filepath.Join(m.attachmentsRoot(), parent, chatID)
	}
	return ""
}

// subagentParent is the session a subagent ran in (its transcript's folder), "" when it is not found. A subagent never
// moves: it is looked up once (only when its history has a picture to save), then remembered.
func (m *Manager) subagentParent(id string) string {
	if p, ok := m.subagentParents.Load(id); ok {
		return p.(string)
	}
	path := m.findSubagentTranscript(id) // "" for an id that is not a subagent's
	if path == "" {
		return ""
	}
	// <project>/<sessionId>/subagents/agent-x.jsonl
	parent := filepath.Base(filepath.Dir(filepath.Dir(path)))
	if !sessionIDRe.MatchString(parent) {
		return ""
	}
	m.subagentParents.Store(id, parent)
	return parent
}

// storeInlineMedia writes base64 data once to dir (named after its content, so the same picture is one file however
// often the history is read) and returns its path.
func (m *Manager) storeInlineMedia(dir, data, mediaType string) (string, error) {
	sum := sha1.Sum([]byte(data))
	path := filepath.Join(dir, "inline-"+hex.EncodeToString(sum[:10])+inlineMediaExt(mediaType))
	if st, err := os.Stat(path); err == nil && st.Size() > 0 {
		return path, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(data))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".inline-*.tmp")
	if err != nil {
		return "", err
	}
	_, werr := tmp.Write(raw)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp.Name())
		if werr != nil {
			return "", werr
		}
		return "", cerr
	}
	_ = os.Chmod(tmp.Name(), 0o600)
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return "", err
	}
	return path, nil
}

func inlineMediaExt(mediaType string) string {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "image/png":
		return ".png"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "application/pdf":
		return ".pdf"
	case "text/plain":
		return ".txt"
	}
	return ".bin"
}
