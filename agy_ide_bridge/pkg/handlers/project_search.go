package handlers

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gemini-server/pkg/procgroup"
)

const (
	projectSearchLimit       = 500
	projectSearchFileLimit   = 5 << 20 // matches the IDE text editor
	projectReplacementLimit  = 1024
	projectPreviewSizeLimit  = 1 << 20
	projectSearchRequestSize = 128 << 10
)

// Serialize writes through the editor so a replacement cannot race a normal save at its hash check.
var editorFileWrites sync.Mutex
var errProjectFileChanged = errors.New("The file changed after preview")

type projectSearchQuery struct {
	Root          string   `json:"root"`
	Query         string   `json:"query"`
	Include       []string `json:"include"`
	Exclude       []string `json:"exclude"`
	CaseSensitive bool     `json:"caseSensitive"`
	Regex         bool     `json:"regex"`
	WholeWord     bool     `json:"wholeWord"`
	Replacement   *string  `json:"replacement"` // present only when building a preview
}

type projectMatchRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type projectSearchLine struct {
	File      string            `json:"file"`
	Path      string            `json:"path"`
	Line      int               `json:"line"`
	Column    int               `json:"column"` // zero-based UTF-16 range for the Android editor
	EndColumn int               `json:"endColumn"`
	Text      string            `json:"text"`
	Highlight projectMatchRange `json:"highlight"` // UTF-16 range in the displayed snippet

	offset int
	raw    string
	ranges []projectMatchRange
}

type projectSearchResults struct {
	Lines     []projectSearchLine `json:"lines"`
	Truncated bool                `json:"truncated"`
}

type projectPreviewLine struct {
	Line   int    `json:"line"`
	Before string `json:"before"`
	After  string `json:"after"`
}

type projectFilePreview struct {
	File       string               `json:"file"`
	Path       string               `json:"path"`
	Hash       string               `json:"hash,omitempty"`
	ResultHash string               `json:"resultHash,omitempty"`
	Lines      []projectPreviewLine `json:"lines,omitempty"`
	Ranges     []projectMatchRange  `json:"ranges,omitempty"`
	Issue      string               `json:"issue,omitempty"`
}

type projectReplaceRequest struct {
	Root        string              `json:"root"`
	File        string              `json:"file"`
	Hash        string              `json:"hash"`
	ResultHash  string              `json:"resultHash"`
	Replacement string              `json:"replacement"`
	Ranges      []projectMatchRange `json:"ranges"`
}

func projectRequest(w http.ResponseWriter, r *http.Request, dest interface{}) bool {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		projectSearchError(w, http.StatusMethodNotAllowed, "Use POST for project search")
		return false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, projectSearchRequestSize)).Decode(dest); err != nil {
		projectSearchError(w, http.StatusBadRequest, "Invalid project search request")
		return false
	}
	return true
}

func projectSearchError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func projectRoot(path string) (string, error) {
	if path == "" || !filepath.IsAbs(expandHome(path)) {
		return "", errors.New("Select a project folder")
	}
	root := filepath.Clean(expandHome(path))
	if !dirExists(root) {
		return "", errors.New("The project folder is unavailable")
	}
	return root, nil
}

func (h *Handler) ProjectSearchHandler(w http.ResponseWriter, r *http.Request) {
	var q projectSearchQuery
	if !projectRequest(w, r, &q) {
		return
	}
	root, err := projectRoot(q.Root)
	if err != nil {
		projectSearchError(w, http.StatusBadRequest, err.Error())
		return
	}
	if q.Query == "" || len(q.Query) > 4096 || strings.ContainsAny(q.Query, "\x00\r\n") ||
		len(q.Include)+len(q.Exclude) > 30 || (q.Replacement != nil && !validProjectReplacement(*q.Replacement)) {
		projectSearchError(w, http.StatusBadRequest, "Search and replacement must fit on one line. Use up to 30 path filters.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	result, err := searchProject(ctx, root, q)
	if err != nil {
		if r.Context().Err() == nil {
			projectSearchError(w, http.StatusUnprocessableEntity, err.Error())
		}
		return
	}
	if q.Replacement == nil {
		writeJSON(w, http.StatusOK, result)
		return
	}
	if result.Truncated {
		projectSearchError(w, http.StatusUnprocessableEntity, "Too many matches to preview. Narrow the search with a path filter.")
		return
	}
	previews := previewProject(ctx, root, result.Lines, *q.Replacement)
	if ctx.Err() != nil {
		projectSearchError(w, http.StatusRequestTimeout, "The replacement preview timed out. Narrow the search with a path filter.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"files": previews})
}

func searchProject(ctx context.Context, root string, q projectSearchQuery) (projectSearchResults, error) {
	result := projectSearchResults{Lines: []projectSearchLine{}}
	args := []string{"--no-config", "--json", "--no-require-git", "--crlf", "--encoding", "none", "--max-filesize", "5M"}
	if runtime.GOOS == "android" {
		args = append(args, "--threads", "2")
	}
	if !q.Regex {
		args = append(args, "--fixed-strings")
	}
	if !q.CaseSensitive {
		args = append(args, "--ignore-case")
	}
	if q.WholeWord {
		args = append(args, "--word-regexp")
	}
	includes, err := projectIncludes(q.Include)
	if err != nil {
		return result, err
	}
	// Positive ripgrep globs can override project ignore rules. Match includes against the paths
	// that ripgrep already decided to search; negative globs can safely prune directories early.
	for _, exclude := range q.Exclude {
		args = append(args, "--glob", "!"+exclude)
	}
	args = append(args, "-e", q.Query, "--", ".")
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(ctx, "rg", args...)
	cmd.Dir = root
	procgroup.HideConsole(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return result, errors.New("Could not start project search")
	}
	// Retain only enough diagnostics to distinguish an invalid pattern from a failed search.
	diagnostics := &searchDiagnostics{}
	cmd.Stderr = diagnostics
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return result, errors.New("Ripgrep (rg) is unavailable on the IDE bridge")
		}
		return result, errors.New("Could not start project search")
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 32<<10), 8<<20)
	count := 0
	for scanner.Scan() {
		var event struct {
			Type string `json:"type"`
			Data struct {
				Path       rgText              `json:"path"`
				Lines      rgText              `json:"lines"`
				Line       int                 `json:"line_number"`
				Offset     int                 `json:"absolute_offset"`
				Submatches []projectMatchRange `json:"submatches"`
			} `json:"data"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			stop()
			_ = cmd.Wait()
			return result, errors.New("The IDE bridge could not read ripgrep's results")
		}
		if event.Type != "match" || len(event.Data.Submatches) == 0 {
			continue
		}
		data := event.Data
		name := filepath.Clean(filepath.FromSlash(data.Path.String()))
		raw := data.Lines.String()
		file := filepath.ToSlash(name)
		if !filepath.IsLocal(name) || name == "." || !utf8.ValidString(name) || !utf8.ValidString(raw) ||
			!matchesProjectIncludes(file, includes) {
			continue
		}
		if count+len(data.Submatches) > projectSearchLimit {
			result.Truncated = true
			if count == projectSearchLimit || q.Replacement != nil {
				break
			}
			data.Submatches = data.Submatches[:projectSearchLimit-count]
		}
		first := data.Submatches[0]
		if first.Start < 0 || first.End < first.Start || first.End > len(raw) {
			continue
		}
		lineEnd := len(trimSearchLine(raw))
		start := min(first.Start, lineEnd)
		end := min(first.End, lineEnd)
		column := searchUTF16Length(raw[:start])
		snippet, highlight := projectSnippet(raw, first)
		match := projectSearchLine{
			File: file, Path: filepath.Join(root, name),
			Line: data.Line, Column: column, EndColumn: column + searchUTF16Length(raw[start:end]),
			Text: snippet, Highlight: highlight,
		}
		if q.Replacement != nil {
			// Previews only keep lines small enough for a useful before-and-after review.
			if len(raw) <= 16<<10 {
				match.raw = raw
			}
			match.offset, match.ranges = data.Offset, data.Submatches
		}
		result.Lines = append(result.Lines, match)
		count += len(data.Submatches)
		if q.Replacement == nil && count == projectSearchLimit {
			result.Truncated = true
		}
		if result.Truncated {
			break
		}
	}
	scanErr := scanner.Err()
	if result.Truncated || scanErr != nil {
		stop()
	}
	err = cmd.Wait()
	switch {
	case result.Truncated:
		return result, nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		if q.Replacement == nil && len(result.Lines) > 0 {
			result.Truncated = true
			return result, nil
		}
		return result, errors.New("Project search timed out. Narrow the search with a path filter.")
	case scanErr != nil:
		return result, errors.New("A matching line is too large to process. Narrow the search with a path filter.")
	case err == nil:
		return result, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return result, nil
	}
	if message := strings.TrimSpace(diagnostics.String()); message != "" {
		return result, errors.New(message)
	}
	return result, errors.New("Project search could not finish")
}

func projectIncludes(patterns []string) ([][]string, error) {
	globs := make([][]string, 0, len(patterns))
	for _, pattern := range patterns {
		pattern = strings.TrimPrefix(pattern, "./")
		if strings.HasSuffix(pattern, "/") {
			pattern += "**"
		}
		parts := strings.Split(pattern, "/")
		if len(pattern) > 256 {
			return nil, errors.New("An include pattern is too long")
		}
		for _, part := range parts {
			if _, err := path.Match(part, ""); err != nil {
				return nil, fmt.Errorf("Invalid include pattern: %s", pattern)
			}
		}
		globs = append(globs, parts)
	}
	return globs, nil
}

func matchesProjectIncludes(file string, patterns [][]string) bool {
	if len(patterns) == 0 {
		return true
	}
	parts := strings.Split(file, "/")
	for _, pattern := range patterns {
		if len(pattern) == 1 {
			if match, _ := path.Match(pattern[0], parts[len(parts)-1]); match {
				return true
			}
			continue
		}
		// Each position records how many path segments can be consumed by the current prefix.
		matched := make([]bool, len(parts)+1)
		matched[0] = true
		for _, glob := range pattern {
			if glob == "**" {
				for i := 1; i < len(matched); i++ {
					matched[i] = matched[i] || matched[i-1]
				}
			} else {
				for i := len(parts); i > 0; i-- {
					ok, _ := path.Match(glob, parts[i-1])
					matched[i] = matched[i-1] && ok
				}
				matched[0] = false
			}
		}
		if matched[len(parts)] {
			return true
		}
	}
	return false
}

type searchDiagnostics struct{ data []byte }

func (d *searchDiagnostics) Write(p []byte) (int, error) {
	room := min(2048-len(d.data), len(p))
	d.data = append(d.data, p[:room]...)
	return len(p), nil
}

func (d *searchDiagnostics) String() string { return string(d.data) }

func searchUTF16Length(s string) int {
	count := 0
	for _, char := range s {
		count++
		if char > 0xffff {
			count++
		}
	}
	return count
}

func trimSearchLine(line string) string {
	return strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
}

func projectSnippet(line string, match projectMatchRange) (string, projectMatchRange) {
	line = trimSearchLine(line)
	start := min(match.Start, len(line))
	end := min(match.End, len(line))
	left := max(0, start-32)
	for left < start && !utf8.RuneStart(line[left]) {
		left++
	}
	right := min(len(line), left+260)
	for right < len(line) && !utf8.RuneStart(line[right]) {
		right--
	}
	prefix, suffix := "", ""
	if left > 0 {
		prefix = "…"
	}
	if right < len(line) {
		suffix = "…"
	}
	return prefix + line[left:right] + suffix, projectMatchRange{
		Start: searchUTF16Length(prefix + line[left:start]),
		End:   searchUTF16Length(prefix + line[left:min(end, right)]),
	}
}

func validProjectReplacement(text string) bool {
	return len(text) <= projectReplacementLimit && !strings.ContainsAny(text, "\x00\r\n")
}

func previewProject(ctx context.Context, root string, lines []projectSearchLine, replacement string) []projectFilePreview {
	files := make([]projectFilePreview, 0)
	byFile := make(map[string][]projectSearchLine)
	for _, line := range lines {
		if _, exists := byFile[line.File]; !exists {
			files = append(files, projectFilePreview{File: line.File, Path: line.Path})
		}
		byFile[line.File] = append(byFile[line.File], line)
	}
	remaining := projectPreviewSizeLimit
	for i := range files {
		if ctx.Err() != nil {
			break
		}
		file := &files[i]
		path, data, err := readProjectText(root, file.File)
		if err == nil {
			file.Path = path
			var size int
			size, err = previewProjectFile(file, data, byFile[file.File], replacement, remaining)
			if err == nil {
				remaining -= size
			}
		}
		if err != nil {
			file.Issue = err.Error()
			file.Hash, file.ResultHash, file.Lines, file.Ranges = "", "", nil, nil
		}
	}
	return files
}

func previewProjectFile(file *projectFilePreview, data []byte, lines []projectSearchLine, replacement string, available int) (int, error) {
	size := 0
	for _, line := range lines {
		if line.raw == "" {
			return 0, errors.New("A matching line is too long to preview")
		}
		if line.offset < 0 || line.offset > len(data)-len(line.raw) ||
			!bytes.Equal(data[line.offset:line.offset+len(line.raw)], []byte(line.raw)) {
			return 0, errors.New("This file changed during search. Run the preview again.")
		}
		after, err := editProjectText([]byte(line.raw), line.ranges, replacement)
		if err != nil {
			return 0, err
		}
		if bytes.Equal(after, []byte(line.raw)) {
			continue
		}
		size += len(line.raw) + len(after)
		if size > available {
			return 0, errors.New("The preview size limit was reached. Narrow the search to edit this file.")
		}
		file.Lines = append(file.Lines, projectPreviewLine{Line: line.Line, Before: trimSearchLine(line.raw), After: trimSearchLine(string(after))})
		for _, span := range line.ranges {
			file.Ranges = append(file.Ranges, projectMatchRange{Start: line.offset + span.Start, End: line.offset + span.End})
		}
	}
	if len(file.Ranges) > 0 {
		updated, err := editProjectText(data, file.Ranges, replacement)
		if err != nil {
			return 0, err
		}
		file.Hash = fmt.Sprintf("%x", sha256.Sum256(data))
		file.ResultHash = fmt.Sprintf("%x", sha256.Sum256(updated))
	}
	return size, nil
}

func editProjectText(data []byte, ranges []projectMatchRange, replacement string) ([]byte, error) {
	var out bytes.Buffer
	offset := 0
	for _, span := range ranges {
		if span.Start < offset || span.End < span.Start || span.End > len(data) ||
			(span.Start < len(data) && !utf8.RuneStart(data[span.Start])) ||
			(span.End < len(data) && !utf8.RuneStart(data[span.End])) {
			return nil, errors.New("A match changed or is outside the file")
		}
		out.Write(data[offset:span.Start])
		out.WriteString(replacement)
		offset = span.End
	}
	out.Write(data[offset:])
	if out.Len() > projectSearchFileLimit {
		return nil, errors.New("The replacement would exceed the editor's 5 MiB limit")
	}
	return out.Bytes(), nil
}

func readProjectText(root, relative string) (string, []byte, error) {
	name := filepath.FromSlash(relative)
	if !filepath.IsLocal(name) || name == "." {
		return "", nil, errors.New("The file is outside the project")
	}
	path := filepath.Join(root, name)
	parent, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", nil, err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, errors.New("The file is no longer available")
	}
	// Root aliases are fine. A link within the project is never a replacement target.
	if filepath.Join(parent, name) != resolved {
		return "", nil, errors.New("Symbolic links are skipped")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > projectSearchFileLimit {
		return "", nil, errors.New("This file is not an editable project text file")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", nil, errors.New("Could not read the project file")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, projectSearchFileLimit+1))
	if err != nil || len(data) > projectSearchFileLimit || !utf8.Valid(data) || bytes.IndexByte(data, 0) != -1 {
		return "", nil, errors.New("This file is not editable UTF-8 text")
	}
	return path, data, nil
}

func (h *Handler) ProjectReplaceHandler(w http.ResponseWriter, r *http.Request) {
	var req projectReplaceRequest
	if !projectRequest(w, r, &req) {
		return
	}
	root, err := projectRoot(req.Root)
	if err != nil {
		projectSearchError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.Hash) != 64 || len(req.ResultHash) != 64 || req.Hash == req.ResultHash ||
		len(req.Ranges) == 0 || len(req.Ranges) > projectSearchLimit || !validProjectReplacement(req.Replacement) {
		projectSearchError(w, http.StatusBadRequest, "Invalid replacement preview")
		return
	}
	editorFileWrites.Lock()
	defer editorFileWrites.Unlock()
	if r.Context().Err() != nil {
		return
	}
	path, before, err := readProjectText(root, req.File)
	if err != nil {
		projectSearchError(w, http.StatusConflict, err.Error())
		return
	}
	diskHash := fmt.Sprintf("%x", sha256.Sum256(before))
	if diskHash == req.ResultHash {
		// The exact preview may already be on disk if the client retried after losing the response.
		writeJSON(w, http.StatusOK, map[string]string{"hash": diskHash})
		return
	}
	if diskHash != req.Hash {
		projectSearchError(w, http.StatusConflict, errProjectFileChanged.Error())
		return
	}
	after, err := editProjectText(before, req.Ranges, req.Replacement)
	if err != nil {
		projectSearchError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if fmt.Sprintf("%x", sha256.Sum256(after)) != req.ResultHash {
		projectSearchError(w, http.StatusBadRequest, "The replacement does not match the preview")
		return
	}
	if r.Context().Err() != nil {
		return
	}
	err = stageEditorFile(path, after, func() error {
		if err := r.Context().Err(); err != nil {
			return err
		}
		_, current, err := readProjectText(root, req.File)
		if err != nil || !bytes.Equal(before, current) {
			return errProjectFileChanged
		}
		return nil
	})
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		if errors.Is(err, errProjectFileChanged) {
			projectSearchError(w, http.StatusConflict, err.Error())
		} else {
			projectSearchError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	h.NotifyGitChanged(path)
	writeJSON(w, http.StatusOK, map[string]string{"hash": req.ResultHash})
}
