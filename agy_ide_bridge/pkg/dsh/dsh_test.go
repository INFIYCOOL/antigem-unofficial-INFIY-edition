package dsh

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemini-server/pkg/attention"

	"github.com/klauspost/compress/zstd"
)

// The originals the Android fixes replace, as published (node-addon-require-builtin 0.1.10,
// @deepseek-ai/node-addon-system 0.1.2; the flock body is shortened).
const originalRequireBuiltin = `"use strict";
var __importDefault = (this && this.__importDefault) || function (mod) {
    return (mod && mod.__esModule) ? mod : { "default": mod };
};
Object.defineProperty(exports, "__esModule", { value: true });
exports.requireBuiltin = requireBuiltin;
exports.isAllowedInternalId = isAllowedInternalId;
exports.getBindingInfo = getBindingInfo;
const node_path_1 = __importDefault(require("node:path"));
const { createEntryApi } = require('node-addon-native-custom-loader');
const api = createEntryApi(node_path_1.default.resolve(__dirname, '..'));
function requireBuiltin(moduleId) {
    return api.requireBuiltin(moduleId);
}
function isAllowedInternalId(moduleId) {
    return api.isAllowedInternalId(moduleId);
}
function getBindingInfo() {
    return api.getBindingInfo();
}
exports.default = {
    requireBuiltin,
    isAllowedInternalId,
    getBindingInfo,
};
`

const originalFlock = `/** Lazy POSIX flock entry; importing it does not load a native addon. */
import { createRequire } from 'node:module';
import { dirname, join } from 'node:path';
import { getSystemErrorName } from 'node:util';
let binding;
function loadBinding() {
    if (binding)
        return binding;
    const { platform, arch } = process;
    if (platform !== 'linux' && platform !== 'darwin') {
        throw Object.assign(new Error(` + "`flock is not supported on ${platform}-${arch}`" + `), {
            code: 'ERR_FLOCK_UNSUPPORTED_PLATFORM',
            syscall: 'flock',
        });
    }
    return binding;
}
export async function tryLockExclusive(fd) {
    const errno = await new Promise((resolve) => {
        loadBinding().tryLock(fd, resolve);
    });
}
`

func TestReplacementsExportWhatTheOriginalsExport(t *testing.T) {
	for _, c := range []struct{ original, replacement string }{
		{originalRequireBuiltin, requireBuiltinJS},
		{originalFlock, flockJS},
	} {
		got, want := exportedNames(c.original), exportedNames(c.replacement)
		if strings.Join(got, ",") != strings.Join(want, ",") || len(got) == 0 {
			t.Fatalf("original exports %v, replacement %v", got, want)
		}
	}
	if got := strings.Join(exportedNames(originalRequireBuiltin), ","); got != "default,getBindingInfo,isAllowedInternalId,requireBuiltin" {
		t.Fatalf("require-builtin exports %s", got)
	}
	if got := strings.Join(exportedNames(originalFlock), ","); got != "tryLockExclusive" {
		t.Fatalf("flock exports %s", got)
	}
}

func TestExportedNamesForms(t *testing.T) {
	js := "export { a as b, c };\nexport const d = 1;\nexport function* e() {}\nexport class F {}\nexport default 1;\nexport * from './x.js';\nmodule.exports = {};\nif (exports.x == 1) {}\n"
	if got := strings.Join(exportedNames(js), ","); got != "*,F,b,c,d,default,e,module.exports" {
		t.Fatalf("got %s", got)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeInstall is an npm prefix with the packages the fixes touch, including a nested second copy of one of them.
func fakeInstall(t *testing.T) string {
	dir := t.TempDir()
	nm := filepath.Join(dir, "node_modules")
	writeFile(t, filepath.Join(nm, "node-addon-require-builtin", "package.json"), `{"version":"0.1.10"}`)
	writeFile(t, filepath.Join(nm, "node-addon-require-builtin", "lib", "index.js"), originalRequireBuiltin)
	nested := filepath.Join(nm, "@deepseek-ai", "x", "node_modules", "node-addon-require-builtin")
	writeFile(t, filepath.Join(nested, "package.json"), `{"version":"0.1.9"}`)
	writeFile(t, filepath.Join(nested, "lib", "index.js"), originalRequireBuiltin)
	writeFile(t, filepath.Join(nm, "@deepseek-ai", "node-addon-system", "package.json"), `{"version":"0.1.2"}`)
	writeFile(t, filepath.Join(nm, "@deepseek-ai", "node-addon-system", "lib", "flock.js"), originalFlock)
	writeFile(t, filepath.Join(nm, "@vscode", "ripgrep", "package.json"), `{"version":"1.18.0"}`)
	writeFile(t, filepath.Join(nm, ".package-lock.json"), `{"packages":{
		"node_modules/node-addon-require-builtin":{},
		"node_modules/@deepseek-ai/x/node_modules/node-addon-require-builtin":{},
		"node_modules/@deepseek-ai/node-addon-system":{},
		"node_modules/@vscode/ripgrep":{}}}`)
	return dir
}

func TestApplyFixesToEveryCopy(t *testing.T) {
	dir := fakeInstall(t)
	copies := packageCopies(dir, "node-addon-require-builtin")
	if len(copies) != 2 {
		t.Fatalf("copies: %v", copies)
	}
	for _, f := range androidFixes {
		for _, c := range packageCopies(dir, f.pkg) {
			if err := f.apply(c); err != nil {
				t.Fatal(err)
			}
			// applying again (a repair of an installed version) changes nothing
			if err := f.apply(c); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range copies {
		b, _ := os.ReadFile(filepath.Join(c, "lib", "index.js"))
		if string(b) != requireBuiltinJS {
			t.Fatalf("%s not replaced", c)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "node_modules", "@deepseek-ai", "node-addon-system", "lib", "flock.js"))
	if string(b) != flockJS {
		t.Fatal("flock.js not replaced")
	}
}

// fakePnpmInstall is a pnpm layout: each version once in node_modules/.pnpm, linked from its dependents, from the
// hidden hoist folder and (direct dependencies) from the top of node_modules.
func fakePnpmInstall(t *testing.T) string {
	dir := t.TempDir()
	nm := filepath.Join(dir, "node_modules")
	store := filepath.Join(nm, ".pnpm")
	pkg := func(entry, name, version string, files map[string]string) string {
		p := filepath.Join(store, entry, "node_modules", filepath.FromSlash(name))
		writeFile(t, filepath.Join(p, "package.json"), `{"version":"`+version+`"}`)
		for f, c := range files {
			writeFile(t, filepath.Join(p, filepath.FromSlash(f)), c)
		}
		return p
	}
	link := func(target, at string) {
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(filepath.Dir(at), target)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(rel, at); err != nil {
			t.Fatal(err)
		}
	}
	rb := pkg("node-addon-require-builtin@0.1.10", "node-addon-require-builtin", "0.1.10", map[string]string{"lib/index.js": originalRequireBuiltin})
	pkg("node-addon-require-builtin@0.1.9", "node-addon-require-builtin", "0.1.9", map[string]string{"lib/index.js": originalRequireBuiltin})
	link(rb, filepath.Join(store, "@deepseek-ai+dsh-app-boot@1.0.0", "node_modules", "node-addon-require-builtin"))
	link(rb, filepath.Join(store, "node_modules", "node-addon-require-builtin"))
	pkg("@deepseek-ai+node-addon-system@0.1.2", "@deepseek-ai/node-addon-system", "0.1.2", map[string]string{"lib/flock.js": originalFlock})
	pkg("@vscode+ripgrep@1.18.0", "@vscode/ripgrep", "1.18.0", nil)
	pkg("sharp@0.35.5_@types+node@26.6.11", "sharp", "0.35.5", nil)
	dsh := pkg("@deepseek-ai+dsh@0.2.2-rc.5_70dd1ebb", "@deepseek-ai/dsh", "0.2.2-rc.5", map[string]string{"lib/bin.js": ""})
	link(dsh, filepath.Join(nm, "@deepseek-ai", "dsh"))
	return dir
}

func TestPnpmLayout(t *testing.T) {
	dir := fakePnpmInstall(t)
	if !pnpmInstalled(dir) || pnpmInstalled(fakeInstall(t)) {
		t.Fatal("pnpmInstalled")
	}
	// two versions, each once although three links point at 0.1.10
	copies := packageCopies(dir, "node-addon-require-builtin")
	if len(copies) != 2 {
		t.Fatalf("copies: %v", copies)
	}
	for _, f := range androidFixes {
		cs := packageCopies(dir, f.pkg)
		if len(cs) == 0 {
			t.Fatalf("%s not found", f.pkg)
		}
		for _, c := range cs {
			if err := f.apply(c); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range copies {
		if b, _ := os.ReadFile(filepath.Join(c, "lib", "index.js")); string(b) != requireBuiltinJS {
			t.Fatalf("%s not replaced", c)
		}
	}
	// the links see the replaced file
	if b, _ := os.ReadFile(filepath.Join(dir, "node_modules", ".pnpm", "node_modules", "node-addon-require-builtin", "lib", "index.js")); string(b) != requireBuiltinJS {
		t.Fatal("hoisted link does not see the fix")
	}
	if v := firstPackageVersion(dir, "sharp"); v != "0.35.5" {
		t.Fatalf("sharp version %q", v)
	}
	if v := firstPackageVersion(dir, "@deepseek-ai/dsh"); v != "0.2.2-rc.5" {
		t.Fatalf("dsh version %q", v)
	}
	if _, err := os.Stat(binJS(dir)); err != nil {
		t.Fatalf("bin.js through the top link: %v", err)
	}
	rg := filepath.Join(t.TempDir(), "rg")
	writeFile(t, rg, "#!/bin/sh\n")
	if err := linkRipgrep(dir, rg); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "node_modules", "@vscode", "ripgrep-android-"+nodeArch(), "package.json"))
	if !strings.Contains(string(b), `"version": "1.18.0"`) {
		t.Fatalf("ripgrep stand-in: %s", b)
	}
}

func TestChangedOriginalIsRefused(t *testing.T) {
	dir := fakeInstall(t)
	path := filepath.Join(dir, "node_modules", "@deepseek-ai", "node-addon-system", "lib", "flock.js")
	changed := originalFlock + "export async function unlock(fd) {}\n"
	writeFile(t, path, changed)
	err := androidFixes[1].apply(filepath.Join(dir, "node_modules", "@deepseek-ai", "node-addon-system"))
	if err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("expected a refusal, got %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != changed {
		t.Fatal("a refused file was overwritten")
	}
	// a missing file is refused too
	if err := androidFixes[0].apply(t.TempDir()); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestLinkRipgrep(t *testing.T) {
	dir := fakeInstall(t)
	rg := filepath.Join(t.TempDir(), "rg")
	writeFile(t, rg, "#!/bin/sh\n")
	if err := linkRipgrep(dir, rg); err != nil {
		t.Fatal(err)
	}
	pkgDir := filepath.Join(dir, "node_modules", "@vscode", "ripgrep-android-"+nodeArch())
	if target, err := os.Readlink(filepath.Join(pkgDir, "bin", "rg")); err != nil || target != rg {
		t.Fatalf("bin/rg → %q, %v", target, err)
	}
	var manifest map[string]string
	b, _ := os.ReadFile(filepath.Join(pkgDir, "package.json"))
	if json.Unmarshal(b, &manifest) != nil || manifest["name"] != "@vscode/ripgrep-android-"+nodeArch() || manifest["version"] != "1.18.0" {
		t.Fatalf("package.json: %s", b)
	}
	// again (repair) replaces it
	if err := linkRipgrep(dir, rg); err != nil {
		t.Fatal(err)
	}
}

func TestVersionAtLeast(t *testing.T) {
	for _, c := range []struct {
		have, want string
		ok         bool
	}{
		{"v26.13.1", "24.9.0", true},
		{"v24.9.0", "24.9.0", true},
		{"v24.8.9", "24.9.0", false},
		{"v24.22.3", "24.9.0", true},
		{"v18.19.1", "24.9.0", false},
		{"0.2.2-rc.5", "0.2.2", true},
		{"", "24.9.0", false},
	} {
		if got := versionAtLeast(c.have, c.want); got != c.ok {
			t.Errorf("versionAtLeast(%q, %q) = %v", c.have, c.want, got)
		}
	}
}

func TestLauncher(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	if !m.ownLauncher() {
		t.Fatal("a missing launcher is ours to write")
	}
	s := m.launcherScript("/usr/bin/node")
	for _, want := range []string{launcherMarker, "--expose-internals", "'--require'", shellQuote(m.l.preload()), shellQuote(binJS(m.l.current())), `"$@"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("launcher misses %q:\n%s", want, s)
		}
	}
	writeFile(t, m.launcherPath(), "#!/bin/sh\nexec my-own-dsh\n")
	if m.ownLauncher() {
		t.Fatal("the user's own dsh command must be kept")
	}
	if shellQuote("it's") != `'it'\''s'` {
		t.Fatal(shellQuote("it's"))
	}
}

func TestRemoveKeepsChatsAndSettings(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	writeFile(t, binJS(m.l.versionDir(pinnedDshVersion)), "")
	if err := m.l.switchCurrent(pinnedDshVersion); err != nil {
		t.Fatal(err)
	}
	if m.l.installedVersion() != pinnedDshVersion || !m.Installed() {
		t.Fatal("not installed")
	}
	writeFile(t, m.l.configFile(), "{}")
	writeFile(t, m.l.preload(), preloadJS)
	writeFile(t, m.launcherPath(), m.launcherScript("/usr/bin/node"))
	chat := filepath.Join(home, ".dsh", "sessions", "x", "session.v4.jsonl.zstd")
	writeFile(t, chat, "chat")

	if err := m.remove(&installJob{}, false, false); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{m.l.versionsDir(), m.l.rtDir(), m.launcherPath()} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s is still there", gone)
		}
	}
	if _, err := os.Lstat(m.l.current()); !os.IsNotExist(err) {
		t.Fatal("current is still there")
	}
	for _, kept := range []string{chat, m.l.configFile()} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("%s was removed", kept)
		}
	}
	if m.Installed() {
		t.Fatal("still installed")
	}

	if err := m.remove(&installJob{}, false, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.l.root); !os.IsNotExist(err) {
		t.Fatal("an empty ~/.local/share/dsh should be removed with the settings")
	}
	if _, err := os.Stat(chat); err != nil {
		t.Fatal("chats must stay when deleteData is false")
	}

	if err := m.remove(&installJob{}, true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".dsh")); !os.IsNotExist(err) {
		t.Fatal("~/.dsh should be removed when deleteData is true")
	}
}

func TestRemovePartialsAndPrune(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	writeFile(t, binJS(m.l.versionDir("0.2.1")), "")
	writeFile(t, binJS(m.l.versionDir(pinnedDshVersion)), "")
	writeFile(t, filepath.Join(m.l.stageDir("0.2.9"), "package.json"), "{}")
	if err := m.l.switchCurrent(pinnedDshVersion); err != nil {
		t.Fatal(err)
	}
	m.removePartials()
	if _, err := os.Stat(m.l.stageDir("0.2.9")); !os.IsNotExist(err) {
		t.Fatal("partial install left")
	}
	m.pruneVersions(&installJob{})
	if _, err := os.Stat(m.l.versionDir("0.2.1")); !os.IsNotExist(err) {
		t.Fatal("old version left")
	}
	if m.l.installedVersion() != pinnedDshVersion {
		t.Fatal("the current version was removed")
	}
}

func TestRoutes(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	get := func(path string) (int, map[string]interface{}) {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var body map[string]interface{}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, body
	}
	code, st := get("/api/dsh/status")
	if code != http.StatusOK || st["pinned_version"] != pinnedDshVersion || st["installed"] != false || st["running"] != false {
		t.Fatalf("status %d %v", code, st)
	}
	if code, job := get("/api/dsh/cli/job"); code != http.StatusOK || job["success"] != true || job["job"] != nil {
		t.Fatalf("job %d %v", code, job)
	}
	if code, _ := get("/api/dsh/nope"); code != http.StatusNotFound {
		t.Fatalf("unknown route: %d", code)
	}

	custom := NewManager(home, home, filepath.Join(home, "bin", "dsh"))
	rec := httptest.NewRecorder()
	custom.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/dsh/cli/install", nil))
	if !strings.Contains(rec.Body.String(), "--dsh-bin") {
		t.Fatalf("install with --dsh-bin: %s", rec.Body.String())
	}
}

func sailProvider() CustomProvider {
	return CustomProvider{ID: "sail", Name: "Sail", BaseURL: "https://api.sailresearch.com/v1/",
		Compat: map[string]interface{}{"supportsStore": false, "supportsReasoningEffort": true, "thinkingFormat": "openai"},
		Models: []CustomModel{{ID: "deepseek-ai/DeepSeek-V4.1-Flash-1017", Name: "DeepSeek V4.1 Flash", Context: 1048576, MaxTokens: 384000,
			Images: true, Efforts: []string{"off", "low", "medium", "high", "max"}}}}
}

func TestCustomProviderRoute(t *testing.T) {
	r := sailProvider().piAiRoute()
	b, _ := json.Marshal(r)
	for _, want := range []string{`"apiKeyEnv":"ANTIGEM_DSH_KEY_SAIL"`, `"api":"openai-completions"`, `"baseURL":"https://api.sailresearch.com/v1"`,
		`"input":["text","image"]`, `"off":"none"`, `"high":"high"`, `"contextWindow":1048576`, `"supportsStore":false`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("route misses %s: %s", want, b)
		}
	}
}

func TestValidateCustomProviders(t *testing.T) {
	if err := validateCustomProviders([]CustomProvider{sailProvider()}); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(p *CustomProvider){
		"id":        func(p *CustomProvider) { p.ID = "Sail" },
		"built-in":  func(p *CustomProvider) { p.ID = "openrouter" },
		"url":       func(p *CustomProvider) { p.BaseURL = "api.example.com" },
		"api":       func(p *CustomProvider) { p.API = "grpc" },
		"compat":    func(p *CustomProvider) { p.Compat = map[string]interface{}{"openRouterRouting": true} },
		"no models": func(p *CustomProvider) { p.Models = nil },
		"effort":    func(p *CustomProvider) { p.Models[0].Efforts = []string{"turbo"} },
	}
	for name, change := range bad {
		p := sailProvider()
		change(&p)
		if err := validateCustomProviders([]CustomProvider{p}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := validateCustomProviders([]CustomProvider{sailProvider(), sailProvider()}); err == nil {
		t.Error("duplicate ids accepted")
	}
}

func TestProfilePatch(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	off := false
	cfg := Config{Provider: "sail", Model: "deepseek-ai/DeepSeek-V4.1-Flash-1017",
		Keys:            map[string]string{"OPENROUTER_API_KEY": "k", customKeyEnv("sail"): "s"},
		CustomProviders: []CustomProvider{sailProvider()},
		Mcp: []McpServer{{Name: "rea", Transport: "stdio", Command: "rea-mcp", Args: []string{"--x"}},
			{Name: "off", Transport: "streamable-http", URL: "http://x", Disabled: true}}}
	cfg.normalize()
	patch := m.profilePatch(cfg)
	for _, want := range []string{"- id: session-title-llm", `"openrouter":{"apiKeyEnv":"OPENROUTER_API_KEY"}`, `"sail":{`,
		"name: './antigem-dsh-control.mjs'", `- id: "antigem-mcp-rea"`, `"command":"rea-mcp"`} {
		if !strings.Contains(patch, want) {
			t.Fatalf("patch misses %s:\n%s", want, patch)
		}
	}
	for _, unwanted := range []string{"antigem-mcp-off", `"anthropic"`} {
		if strings.Contains(patch, unwanted) {
			t.Fatalf("patch has %s:\n%s", unwanted, patch)
		}
	}
	if m.android() != strings.Contains(patch, "danger-full-access") {
		t.Fatal("the sandbox settings belong to Android only")
	}
	cfg.ModelTitles = &off
	if strings.Contains(m.profilePatch(cfg), "session-title-llm") {
		t.Fatal("model titles off")
	}
	// a key change changes what a start reads
	before := m.fingerprint(cfg)
	cfg.Keys["OPENROUTER_API_KEY"] = "other"
	if m.fingerprint(cfg) == before {
		t.Fatal("a new key must restart dsh")
	}
}

func TestSavedModelAndSessionDir(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	id := "session-1234"
	writeFile(t, filepath.Join(home, ".dsh", "sessions", "--proj--", id, "session.v4.jsonl.zstd"), "x")
	if m.sessionDir(id) == "" || m.sessionDir("session-nope") != "" || m.sessionDir("../x") != "" {
		t.Fatal("sessionDir")
	}
	pc := filepath.Join(home, ".dsh", "storages", "session_projcache", "sessions", id+".json")
	writeFile(t, pc, `{"record":{"rows":{"modelSelection":{"val":{"lastUsed":{"provider":"sail","model":"m","reasoningEffort":"high"},"pending":null}}}}}`)
	if sel := m.savedModel(id); sel == nil || sel.Provider != "sail" || sel.Model != "m" || sel.ReasoningEffort != "high" {
		t.Fatalf("savedModel: %+v", sel)
	}
	writeFile(t, pc, `{"record":{"rows":{"modelSelection":{"val":{"lastUsed":{"provider":"sail","model":"m"},"pending":{"provider":"openrouter","model":"x"}}}}}}`)
	if sel := m.savedModel(id); sel == nil || sel.Provider != "openrouter" {
		t.Fatalf("a pending choice wins: %+v", sel)
	}
	if m.savedModel("session-nope") != nil {
		t.Fatal("unknown chat")
	}
}

func TestConfigRouteKeepsKeysPrivate(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	post := func(body string) map[string]interface{} {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/dsh/config", strings.NewReader(body)))
		var out map[string]interface{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if strings.Contains(rec.Body.String(), "secret-1") {
			t.Fatalf("a key was sent back: %s", rec.Body.String())
		}
		return out
	}
	p, _ := json.Marshal(sailProvider())
	out := post(`{"provider":"sail","custom_providers":[` + string(p) + `],"keys":{"ANTIGEM_DSH_KEY_SAIL":"secret-1","OPENROUTER_API_KEY":"secret-1"}}`)
	if out["success"] != true {
		t.Fatalf("%v", out)
	}
	cfg := m.cfg.load()
	if cfg.Model != "deepseek-ai/DeepSeek-V4.1-Flash-1017" || cfg.Keys["ANTIGEM_DSH_KEY_SAIL"] != "secret-1" || !cfg.hasKey("sail") {
		t.Fatalf("saved %+v", cfg)
	}
	if fi, err := os.Stat(m.l.configFile()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("config.json must be 0600: %v %v", fi.Mode(), err)
	}
	// removing the custom provider removes its key; the selected provider must exist
	if out := post(`{"custom_providers":[]}`); out["success"] != false {
		t.Fatal("removing the selected provider was accepted")
	}
	post(`{"provider":"openrouter","custom_providers":[]}`)
	if cfg := m.cfg.load(); cfg.Keys["ANTIGEM_DSH_KEY_SAIL"] != "" || cfg.Keys["OPENROUTER_API_KEY"] == "" || cfg.Model != "deepseek/deepseek-v4-flash" {
		t.Fatalf("after removal %+v", cfg)
	}
	if out := post(`{"keys":{"bad name":"x"}}`); out["success"] == true {
		t.Fatal("bad key name accepted")
	}
}

func TestStripStream(t *testing.T) {
	line := []byte(`{"jsonrpc":"2.0","method":"session.event","params":{"sessionId":"s","event":{"type":"assistant/message","data":{"turn":1,"stream":[1,2,3]}}}}`)
	out := string(stripStream(line))
	if strings.Contains(out, "stream") || !strings.Contains(out, `"turn":1`) {
		t.Fatal(out)
	}
}

// writeLog writes a session log the way dsh does: one zstd frame per flush (here: per line), optionally followed by
// an unfinished frame (dsh still writing).
func writeLog(t *testing.T, path string, lines []string, cutTail bool) {
	t.Helper()
	var buf bytes.Buffer
	for _, l := range lines {
		enc, _ := zstd.NewWriter(&buf)
		_, _ = enc.Write([]byte(l + "\n"))
		_ = enc.Close()
	}
	if cutTail {
		var frame bytes.Buffer
		enc, _ := zstd.NewWriter(&frame)
		_, _ = enc.Write([]byte(`{"type":"turn/start","seq":999,"data":{"turn":9}}` + "\n"))
		_ = enc.Close()
		buf.Write(frame.Bytes()[:frame.Len()/2])
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// chatLog is a three-turn chat with what dsh writes that the app never shows.
func chatLog(id, parent string) []string {
	head := fmt.Sprintf(`{"type":"session","version":4,"id":%q,"createdAt":1000,"cwd":"/p","delegationDepth":0}`, id)
	if parent != "" {
		head = fmt.Sprintf(`{"type":"session","version":4,"id":%q,"createdAt":1000,"cwd":"/p","parentSession":%q,"origin":"subagent","delegationDepth":1}`, id, parent)
	}
	lines := []string{head, `{"type":"permission/preset","seq":0,"time":1,"data":{}}`}
	seq := 1
	for turn := 1; turn <= 3; turn++ {
		for _, l := range []string{
			`{"type":"turn/start","seq":%d,"data":{"turn":%d}}`,
			`{"type":"system/message","seq":%d,"data":{"turn":%d,"text":"SYSTEM PROMPT"}}`,
			`{"type":"user/message","seq":%d,"data":{"turn":%d,"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}}`,
			`{"type":"user/message","seq":%d,"data":{"turn":%d,"source":{"kind":"skill-catalog"},"content":[]}}`,
			`{"type":"request/header","seq":%d,"data":{"turn":%d,"tools":"HUGE"}}`,
			`{"type":"request/context","seq":%d,"data":{"turn":%d,"contextWindow":1000}}`,
			`{"type":"assistant/message","seq":%d,"data":{"turn":%d,"message":{"content":[]},"stream":["RAW"]}}`,
			`{"type":"turn/end","seq":%d,"data":{"turn":%d,"reason":{"kind":"completed"}}}`,
		} {
			lines = append(lines, fmt.Sprintf(l, seq, turn))
			seq++
		}
	}
	return lines
}

func chatDir(home, id string) string {
	return filepath.Join(home, ".dsh", "sessions", "--p--", id)
}

func TestReadTranscriptPages(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	id := "session-a"
	writeLog(t, filepath.Join(chatDir(home, id), "session.v4.jsonl.zstd"), chatLog(id, ""), true)
	types := func(tr *Transcript) string {
		var out []string
		for _, e := range tr.Events {
			var h struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(e, &h)
			out = append(out, h.Type)
		}
		return strings.Join(out, ",")
	}

	all, err := m.ReadTranscript(context.Background(), id, 0, 0, -1, -1)
	if err != nil {
		t.Fatal(err)
	}
	joined := string(bytes.Join(func() [][]byte {
		var b [][]byte
		for _, e := range all.Events {
			b = append(b, e)
		}
		return b
	}(), nil))
	for _, gone := range []string{"SYSTEM PROMPT", "HUGE", "RAW", "skill-catalog"} {
		if strings.Contains(joined, gone) {
			t.Fatalf("%s is in the transcript", gone)
		}
	}
	// 1 preamble + 3 turns × 5 kept events; the unfinished last frame is ignored
	if len(all.Events) != 16 || all.Turns != 3 || all.HasMore || all.FirstSeq != 0 || all.LastSeq != 24 || !strings.Contains(string(all.Header), `"session-a"`) {
		t.Fatalf("all: %d events, turns %d, more %v, seqs %d..%d", len(all.Events), all.Turns, all.HasMore, all.FirstSeq, all.LastSeq)
	}
	if !strings.Contains(types(all), "request/context") {
		t.Fatal("request/context must stay (context meter)")
	}

	last, _ := m.ReadTranscript(context.Background(), id, 1, 0, -1, -1)
	if len(last.Events) != 5 || !last.HasMore || last.FirstSeq != 17 || types(last) != "turn/start,user/message,request/context,assistant/message,turn/end" {
		t.Fatalf("tail 1: %s first %d more %v", types(last), last.FirstSeq, last.HasMore)
	}
	older, _ := m.ReadTranscript(context.Background(), id, 1, 0, last.FirstSeq, -1)
	if older.FirstSeq != 9 || older.LastSeq != 16 || !older.HasMore {
		t.Fatalf("older page %d..%d more %v", older.FirstSeq, older.LastSeq, older.HasMore)
	}
	oldest, _ := m.ReadTranscript(context.Background(), id, 5, 0, older.FirstSeq, -1)
	if oldest.FirstSeq != 0 || oldest.HasMore {
		t.Fatalf("oldest page starts at %d, more %v", oldest.FirstSeq, oldest.HasMore)
	}
	// a byte budget smaller than one turn: the newest turn alone, older ones left for the next page
	small, _ := m.ReadTranscript(context.Background(), id, 5, 1, -1, -1)
	if small.FirstSeq != 17 || !small.HasMore || len(small.Events) != 5 {
		t.Fatalf("max_bytes 1: first %d more %v events %d", small.FirstSeq, small.HasMore, len(small.Events))
	}
	// a budget bigger than the chat changes nothing
	big, _ := m.ReadTranscript(context.Background(), id, 5, 1<<20, -1, -1)
	if big.FirstSeq != 0 || big.HasMore || len(big.Events) != len(all.Events) {
		t.Fatalf("max_bytes 1 MiB: first %d more %v events %d", big.FirstSeq, big.HasMore, len(big.Events))
	}
	after, _ := m.ReadTranscript(context.Background(), id, 0, 0, -1, 20)
	if after.FirstSeq != 22 || after.LastSeq != 24 {
		t.Fatalf("after_seq 20: %d..%d", after.FirstSeq, after.LastSeq)
	}
	cursor := int64(20)
	for i, want := range after.Events {
		page, err := m.ReadTranscript(context.Background(), id, 0, 1, -1, cursor)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Events) != 1 || !bytes.Equal(page.Events[0], want) || page.LastSeq <= cursor || page.HasMore != (i < len(after.Events)-1) {
			t.Fatalf("catch-up page after %d: %d..%d, events=%d, more=%v", cursor, page.FirstSeq, page.LastSeq, len(page.Events), page.HasMore)
		}
		cursor = page.LastSeq
	}
	if _, err := m.ReadTranscript(context.Background(), "session-nope", 0, 0, -1, -1); err == nil {
		t.Fatal("unknown chat")
	}
}

func TestListSessions(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	writeLog(t, filepath.Join(chatDir(home, "session-a"), "session.v4.jsonl.zstd"), chatLog("session-a", ""), false)
	writeLog(t, filepath.Join(chatDir(home, "child-1"), "session.v4.jsonl.zstd"), chatLog("child-1", "session-a"), false)
	writeFile(t, filepath.Join(home, ".dsh", "sessions", "--p--", "session-empty", "session.lock"), "")
	writeFile(t, m.projCacheFile("session-a"), `{"record":{"rows":{"title":{"val":"Calc demo"},"workingDirectory":{"val":"/p/sub"},
		"modelSelection":{"val":{"lastUsed":{"provider":"sail","model":"m","reasoningEffort":"high"}}},
		"tokenUsage":{"val":{"totals":{"uncachedInputTokens":10,"outputTokens":2,"cacheReadTokens":90}}},
		"contextPressure":{"val":{"pressureTokens":100,"contextWindow":1000}},"todos":{"val":null},
		"turnBoundary":{"val":{"lastTurn":3}}}}}`)
	writeFile(t, filepath.Join(home, ".dsh", "storages", "workspace.json"), `{"global":{"archivedSessionIds":["child-1"]}}`)

	list, err := m.ListSessions()
	if err != nil || len(list) != 2 {
		t.Fatalf("%v %v", list, err)
	}
	byID := map[string]SessionInfo{}
	for _, s := range list {
		byID[s.ID] = s
	}
	a := byID["session-a"]
	if a.Title != "Calc demo" || a.Cwd != "/p/sub" || a.Model != "m" || a.ReasoningEffort != "high" || a.Turns != 3 ||
		a.Tokens == nil || a.Tokens.CacheRead != 90 || a.Context == nil || a.Context.Window != 1000 || a.Todos != nil || a.Archived {
		t.Fatalf("session-a: %+v", a)
	}
	if c := byID["child-1"]; c.ParentSession != "session-a" || c.Origin != "subagent" || !c.Archived {
		t.Fatalf("child: %+v", c)
	}

	// the app's title and archive flags win; a changed projection is read again
	_ = m.meta.update(func(c *chatMeta) { c.Titles["session-a"] = "Mine"; c.Archived["child-1"] = false })
	writeFile(t, m.projCacheFile("session-a"), `{"record":{"rows":{"title":{"val":"New dsh title"},"turnBoundary":{"val":{"lastTurn":4}}}}}`)
	future := time.Now().Add(time.Minute)
	_ = os.Chtimes(m.projCacheFile("session-a"), future, future)
	list, _ = m.ListSessions()
	for _, s := range list {
		if s.ID == "session-a" && (s.Title != "Mine" || !s.CustomTitle || s.Turns != 4) {
			t.Fatalf("after changes: %+v", s)
		}
		if s.ID == "child-1" && s.Archived {
			t.Fatal("unarchived in the app")
		}
	}
}

func TestDeleteSessionWithChildren(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	for _, c := range [][2]string{{"session-a", ""}, {"child-1", "session-a"}, {"grandchild", "child-1"}, {"session-b", ""}} {
		writeLog(t, filepath.Join(chatDir(home, c[0]), "session.v4.jsonl.zstd"), chatLog(c[0], c[1]), false)
		writeFile(t, m.projCacheFile(c[0]), "{}")
	}
	_ = m.meta.update(func(c *chatMeta) { c.Titles["session-a"] = "x" })
	if err := m.DeleteSession(context.Background(), "session-a"); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"session-a", "child-1", "grandchild"} {
		if m.sessionDir(gone) != "" {
			t.Fatalf("%s left", gone)
		}
		if _, err := os.Stat(m.projCacheFile(gone)); !os.IsNotExist(err) {
			t.Fatalf("%s projection left", gone)
		}
	}
	if m.sessionDir("session-b") == "" {
		t.Fatal("another chat was deleted")
	}
	if m.meta.load().Titles["session-a"] != "" {
		t.Fatal("meta left")
	}
}

func TestAttachmentFile(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	sha := strings.Repeat("ab", 32)
	writeFile(t, filepath.Join(home, ".dsh", "attachments", "v1", "objects", "ab", sha), "RIFF....WEBP")
	if m.attachmentFile("sha256:"+sha) == "" || m.attachmentFile(sha) == "" {
		t.Fatal("not found")
	}
	for _, bad := range []string{"", "../../etc/passwd", "ab", strings.Repeat("cd", 32), "sha256:" + sha + "/.."} {
		if m.attachmentFile(bad) != "" {
			t.Fatalf("%q accepted", bad)
		}
	}
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/dsh/attachment?sha256="+sha, nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "RIFF....WEBP" || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("%d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
}

func TestCustomProviderOptions(t *testing.T) {
	p := sailProvider()
	p.Headers = map[string]string{"X-Gateway-Key": "g", "HTTP-Referer": "https://antigem.ai"}
	p.DefaultContext, p.DefaultMaxTokens, p.DefaultImages = 128000, 8192, true
	p.CacheRetention, p.TimeoutSec, p.IdleTimeoutSec = "long", 600, 120
	p.Models[0].EffortValues = map[string]string{"off": "disabled", "max": "ultra"}
	if err := validateCustomProviders([]CustomProvider{p}); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(p.piAiRoute())
	for _, want := range []string{`"headers":{"HTTP-Referer":"https://antigem.ai","X-Gateway-Key":"g"}`, `"defaultContextWindow":128000`,
		`"defaultMaxTokens":8192`, `"defaultInput":["text","image"]`, `"cacheRetention":"long"`, `"timeoutMs":600000`,
		`"streamIdleTimeoutMs":120000`, `"off":"disabled"`, `"max":"ultra"`, `"low":"low"`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("route misses %s: %s", want, b)
		}
	}
	bad := map[string]func(p *CustomProvider){
		"header name":      func(p *CustomProvider) { p.Headers = map[string]string{"Bad Header": "x"} },
		"header value":     func(p *CustomProvider) { p.Headers = map[string]string{"X": "a\nb"} },
		"query in base":    func(p *CustomProvider) { p.BaseURL = "https://x/v1?api-version=1" },
		"anthropic compat": func(p *CustomProvider) { p.Compat = map[string]interface{}{"supportsTemperature": false} },
		"cache":            func(p *CustomProvider) { p.CacheRetention = "forever" },
		"effort value":     func(p *CustomProvider) { p.Models[0].EffortValues = map[string]string{"turbo": "x"} },
	}
	for name, change := range bad {
		q := sailProvider()
		change(&q)
		if err := validateCustomProviders([]CustomProvider{q}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for _, base := range []string{"https://api.anthropic.com", "https://api.anthropic.com/v1", "https://api.anthropic.com/v1/"} {
		q := CustomProvider{API: APIAnthropic, BaseURL: base}
		if got := q.piAiRoute()["baseURL"]; got != "https://api.anthropic.com" {
			t.Fatalf("anthropic base %s → %v", base, got)
		}
	}
	if got := (CustomProvider{API: APIGemini, BaseURL: "https://generativelanguage.googleapis.com/v1beta"}).piAiRoute()["baseURL"]; got != "https://generativelanguage.googleapis.com/v1beta" {
		t.Fatalf("gemini base → %v", got)
	}
	a := sailProvider()
	a.API, a.Compat = APIAnthropic, map[string]interface{}{"supportsTemperature": false}
	g := sailProvider()
	g.ID, g.API, g.Compat = "gem", APIGemini, nil
	if err := validateCustomProviders([]CustomProvider{a, g}); err != nil {
		t.Fatalf("anthropic / gemini: %v", err)
	}
}

func TestResponseTimeoutRoutes(t *testing.T) {
	pDefault := sailProvider()
	pOverride := sailProvider()
	pOverride.ID = "sail2"
	pOverride.IdleTimeoutSec, pOverride.TimeoutSec = 120, 400
	// short default (90s): sets streamIdleTimeoutMs only, leaves timeoutMs untouched
	cfg := Config{
		Provider:           "openrouter",
		Keys:               map[string]string{"OPENROUTER_API_KEY": "k"},
		ResponseTimeoutSec: 90,
		CustomProviders:    []CustomProvider{pDefault, pOverride},
	}
	routes := piAiRoutes(cfg)
	or := routes["openrouter"].(map[string]interface{})
	if or["streamIdleTimeoutMs"] != 90000 || or["timeoutMs"] != nil {
		t.Fatalf("openrouter 90s: %v", or)
	}
	sd := routes["sail"].(map[string]interface{})
	if sd["streamIdleTimeoutMs"] != 90000 || sd["timeoutMs"] != nil {
		t.Fatalf("custom fallback 90s: %v", sd)
	}
	so := routes["sail2"].(map[string]interface{})
	if so["streamIdleTimeoutMs"] != 120000 || so["timeoutMs"] != 400000 {
		t.Fatalf("custom override 90s: %v", so)
	}
	// long default (600s > 5 min): raises both streamIdleTimeoutMs and timeoutMs where unset
	cfg.ResponseTimeoutSec = 600
	routes = piAiRoutes(cfg)
	or = routes["openrouter"].(map[string]interface{})
	if or["streamIdleTimeoutMs"] != 600000 || or["timeoutMs"] != 600000 {
		t.Fatalf("openrouter 600s: %v", or)
	}
	so = routes["sail2"].(map[string]interface{})
	if so["streamIdleTimeoutMs"] != 120000 || so["timeoutMs"] != 400000 {
		t.Fatalf("custom override 600s: %v", so)
	}
}

func TestStartEnv(t *testing.T) {
	local := CustomProvider{ID: "ollama", BaseURL: "http://127.0.0.1:11434/v1", Models: []CustomModel{{ID: "qwen3"}}}
	cfg := Config{Provider: "ollama", Keys: map[string]string{customKeyEnv("sail"): "s"}, CustomProviders: []CustomProvider{sailProvider(), local}}
	cfg.normalize()
	env := strings.Join(cfg.startEnv(), "|")
	if !strings.Contains(env, "ANTIGEM_DSH_KEY_SAIL=s") || !strings.Contains(env, "ANTIGEM_DSH_KEY_OLLAMA="+noKeyValue) {
		t.Fatalf("env %s", env)
	}
}

// endpoint answers like each API's real one, checking the login header each API takes
func fakeEndpoint(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Extra") != "yes" {
			http.Error(w, `{"error":{"message":"missing extra header"}}`, http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/openai/v1/models":
			if r.Header.Get("Authorization") != "Bearer k" {
				http.Error(w, `{"error":{"message":"bad key"}}`, http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-x","name":"GPT X","context_length":1000,"architecture":{"input_modalities":["text","image"]},
				"supported_reasoning_efforts":["none","low","high","weird"]},{"id":"plain"}]}`))
		case "/ollama/api/models":
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen3:8b","model":"qwen3:8b","digest":"abc"}]}`))
		case "/anthropic/v1/models":
			if r.Header.Get("x-api-key") != "k" || r.Header.Get("anthropic-version") == "" || r.URL.Query().Get("limit") != "1000" {
				http.Error(w, `{"error":{"message":"bad"}}`, http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-x","display_name":"Claude X","type":"model"}]}`))
		case "/gemini/v1beta/models":
			if r.Header.Get("x-goog-api-key") != "k" {
				http.Error(w, `{"error":{"message":"bad"}}`, http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-x","displayName":"Gemini X","inputTokenLimit":1048576,"outputTokenLimit":65536,
				"supportedGenerationMethods":["generateContent"],"thinking":true},{"name":"models/embed-x","supportedGenerationMethods":["embedContent"]}]}`))
		case "/openai/v1/chat/completions":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
		case "/openai/v1/responses":
			_, _ = w.Write([]byte(`{"object":"response","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}]}`))
		case "/anthropic/v1/messages":
			if r.Header.Get("x-api-key") != "k" {
				http.Error(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`, http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"type":"message","content":[{"type":"text","text":"ok"}]}`))
		case "/gemini/v1beta/models/gemini-x:generateContent":
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestFetchModelsEveryAPI(t *testing.T) {
	srv := fakeEndpoint(t)
	defer srv.Close()
	m := NewManager(t.TempDir(), "", "")
	m.DescribeModels = func(ctx context.Context, entries []map[string]interface{}) []ModelCaps {
		out := make([]ModelCaps, len(entries))
		for i, e := range entries {
			if e["id"] == "plain" {
				yes := true
				out[i] = ModelCaps{Reasoning: &yes, Context: 4096, Detected: "models.dev"}
			}
		}
		return out
	}
	hdr := map[string]string{"X-Extra": "yes"}
	fetch := func(api, base string) []FetchedModel {
		t.Helper()
		ms, err := m.fetchModels(t.Context(), CustomProvider{API: api, BaseURL: srv.URL + base, Headers: hdr}, "k")
		if err != nil {
			t.Fatalf("%s: %v", api, err)
		}
		return ms
	}
	oa := fetch(APIChatCompletions, "/openai/v1")
	if len(oa) != 2 || oa[0].ID != "gpt-x" || oa[0].Name != "GPT X" || strings.Join(oa[0].Efforts, ",") != "off,low,high" || !oa[0].Reasoning {
		t.Fatalf("openai: %+v", oa)
	}
	if oa[1].ID != "plain" || !oa[1].Reasoning || oa[1].Context != 4096 || strings.Join(oa[1].Efforts, ",") != "low,medium,high" || oa[1].Detected != "models.dev" {
		t.Fatalf("catalog fill-in: %+v", oa[1])
	}
	if ol := fetch(APIChatCompletions, "/ollama/api"); len(ol) != 1 || ol[0].ID != "qwen3:8b" {
		t.Fatalf("ollama: %+v", ol)
	}
	for _, base := range []string{"/anthropic/v1", "/anthropic"} {
		if an := fetch(APIAnthropic, base); len(an) != 1 || an[0].ID != "claude-x" || an[0].Name != "Claude X" {
			t.Fatalf("anthropic %s: %+v", base, an)
		}
	}
	ge := fetch(APIGemini, "/gemini/v1beta")
	if len(ge) != 1 || ge[0].ID != "gemini-x" || ge[0].Name != "Gemini X" || !ge[0].Reasoning {
		t.Fatalf("gemini: %+v", ge)
	}
	if _, err := m.fetchModels(t.Context(), CustomProvider{API: APIChatCompletions, BaseURL: srv.URL + "/openai/v1", Headers: hdr}, "wrong"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("a refused key: %v", err)
	}
}

func TestTestProviderEveryAPI(t *testing.T) {
	srv := fakeEndpoint(t)
	defer srv.Close()
	hdr := map[string]string{"X-Extra": "yes"}
	for api, base := range map[string]string{APIChatCompletions: "/openai/v1", APIResponses: "/openai/v1", APIAnthropic: "/anthropic/v1", APIGemini: "/gemini/v1beta"} {
		model := "gpt-x"
		if api == APIGemini {
			model = "gemini-x"
		}
		res := testProvider(t.Context(), CustomProvider{API: api, BaseURL: srv.URL + base, Headers: hdr}, "k", model)
		if !res.OK || res.Reply != "ok" {
			t.Fatalf("%s: %+v", api, res)
		}
	}
	res := testProvider(t.Context(), CustomProvider{API: APIAnthropic, BaseURL: srv.URL + "/anthropic/v1", Headers: hdr}, "bad", "claude-x")
	if res.OK || res.Status != 401 || !strings.Contains(res.Error, "invalid x-api-key") || res.Hint == "" {
		t.Fatalf("refused: %+v", res)
	}
	if res := testProvider(t.Context(), CustomProvider{BaseURL: srv.URL + "/nothing", Headers: hdr}, "k", "m"); res.OK || res.Status != 404 {
		t.Fatalf("wrong URL: %+v", res)
	}
}

func TestProfile(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	cfg := Config{}
	cfg.normalize()
	if err := m.ensureProfile(cfg); err != nil {
		t.Fatal(err)
	}
	doc, bundles := readManifest(m.profileDir())
	if doc["name"] != "dsh-profile-antigem" || strings.Join(bundles, ",") != bundleBase+","+bundleSDK {
		t.Fatalf("new profile: %v %v", doc, bundles)
	}
	for _, f := range []string{"pnpm-workspace.yaml", "cordis.yml", "cordis.patch.yml"} {
		if _, err := os.Stat(filepath.Join(m.profileDir(), f)); err != nil {
			t.Fatalf("%s missing", f)
		}
	}
	// a plugin the user installed (with dsh's plugin manager) stays, after the bridge's bundles
	writeFile(t, filepath.Join(m.profileDir(), "package.json"), `{"name":"dsh-profile-antigem","dependencies":{"dsh-plugin-x":"^1.0.0"},
		"dsh":{"profile":{"bundles":["dsh-plugin-x","@deepseek-ai/dsh-base","@deepseek-ai/dsh-sdk-app"]}},"extra":1}`)
	before := m.fingerprint(cfg)
	cfg.Web, cfg.WebPort = true, 38123
	if err := m.ensureProfile(cfg); err != nil {
		t.Fatal(err)
	}
	doc, bundles = readManifest(m.profileDir())
	if strings.Join(bundles, ",") != bundleBase+","+bundleWeb+","+bundleSDK+",dsh-plugin-x" || doc["extra"] == nil || doc["dependencies"] == nil {
		t.Fatalf("with web: %v %v", bundles, doc)
	}
	if fi, err := os.Stat(filepath.Join(m.profileDir(), "package.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatal("package.json mode")
	}
	if _, err := os.Stat(filepath.Join(m.profileDir(), "node_modules", webLinkPackage, "client.js")); err != nil {
		t.Fatal("chat-link plugin not written")
	}
	if m.fingerprint(cfg) == before {
		t.Fatal("browser access must restart dsh")
	}
	patch := m.profilePatch(cfg)
	for _, want := range []string{"- id: webserver", "port: 38123", "host: 127.0.0.1", "printUrl: false", "openBrowser: false", "name: '" + webLinkPackage + "'"} {
		if !strings.Contains(patch, want) {
			t.Fatalf("patch misses %q:\n%s", want, patch)
		}
	}
	// a plugin installed or removed restarts dsh on its next idle use
	fp := m.fingerprint(cfg)
	writeFile(t, filepath.Join(m.profileDir(), "package.json"), `{"dependencies":{},"dsh":{"profile":{"bundles":[]}}}`)
	if m.fingerprint(cfg) == fp {
		t.Fatal("a plugin change must restart dsh")
	}
	cfg.Web = false
	if err := m.ensureProfile(cfg); err != nil {
		t.Fatal(err)
	}
	if _, bundles = readManifest(m.profileDir()); strings.Contains(strings.Join(bundles, ","), bundleWeb) {
		t.Fatal("web app left after browser access was turned off")
	}
	if strings.Contains(m.profilePatch(cfg), "webserver") {
		t.Fatal("web rows without browser access")
	}
}

func TestWebLinkAndGuards(t *testing.T) {
	if got := webLink("http://127.0.0.1:38123/?dsh-token=abc", "session-1"); got != "http://127.0.0.1:38123/?dsh-token=abc#antigem-session=session-1" {
		t.Fatal(got)
	}
	if got := webLink("http://127.0.0.1:38123/?t=1", ""); got != "http://127.0.0.1:38123/?t=1" {
		t.Fatal(got)
	}
	home := t.TempDir()
	m := NewManager(home, home, "")
	call := func(method, path, body string) map[string]interface{} {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		var out map[string]interface{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	if out := call(http.MethodGet, "/api/dsh/web?session=session-1", ""); out["web_enabled"] != false {
		t.Fatalf("web off: %v", out)
	}
	for _, body := range []string{`{"name":"@deepseek-ai/dsh-sdk-app","enabled":false}`, `{"name":"@deepseek-ai/dsh-web-app","enabled":true}`} {
		if out := call(http.MethodPost, "/api/dsh/plugins/bundle", body); out["success"] != false || !strings.Contains(fmt.Sprint(out["error"]), "AntiGem") {
			t.Fatalf("managed bundle: %v", out)
		}
	}
	if out := call(http.MethodPost, "/api/dsh/plugins/remove", `{"name":"@deepseek-ai/dsh-base"}`); out["success"] != false {
		t.Fatal("removing dsh-base")
	}
	out := call(http.MethodPost, "/api/dsh/config", `{"web":true}`)
	port := m.cfg.load().WebPort
	if out["success"] != true || !m.cfg.load().Web || port < 1024 {
		t.Fatalf("web on: %v port %d", out, port)
	}
	call(http.MethodPost, "/api/dsh/config", `{"web":false}`)
	call(http.MethodPost, "/api/dsh/config", `{"web":true}`)
	if m.cfg.load().WebPort != port {
		t.Fatal("the port must stay (the login cookie is bound to it)")
	}
}

// fakeProc is a live dsh process whose stdin the test reads.
func fakeProc(m *Manager) (*process, *bytes.Buffer) {
	var in bytes.Buffer
	p := &process{gen: 1, stdin: nopCloser{&in}, exited: make(chan struct{}), calls: map[int64]chan rpcResult{}, loaded: map[string]bool{}}
	m.mu.Lock()
	m.proc, m.gen = p, 1
	m.mu.Unlock()
	return p, &in
}

type nopCloser struct{ *bytes.Buffer }

func (nopCloser) Close() error { return nil }

func attnChat(id string) *attention.Chat {
	for _, c := range attention.Default().Snapshot() {
		if c.Agent == attention.DSH && c.ID == id {
			c := c
			return &c
		}
	}
	return nil
}

func dshEvent(sid, typ, data string) []byte {
	return []byte(fmt.Sprintf(`{"jsonrpc":"2.0","method":"session.event","params":{"sessionId":%q,"event":{"type":%q,"seq":1,"data":%s}}}`, sid, typ, data))
}

func TestAttentionFeed(t *testing.T) {
	m := NewManager(t.TempDir(), "", "")
	p, stdin := fakeProc(m)
	sid := "session-attn-1"

	m.handleLine(p, dshEvent(sid, "turn/start", `{"turn":1}`))
	m.handleLine(p, dshEvent(sid, "tool/call", `{"callId":"c1","name":"edit","arguments":"{\"file_path\":\"/p/src/calc.py\"}"}`))
	c := attnChat(sid)
	if c == nil || c.State != attention.Working || c.Step == nil || c.Step.Kind != "edit" || c.Step.Text != "calc.py" {
		t.Fatalf("working: %+v", c)
	}
	m.handleLine(p, dshEvent(sid, "tool/call", `{"callId":"c2","name":"mcp__network__net_status","arguments":"{}"}`))
	if c = attnChat(sid); c.Step.Kind != "tool" || c.Step.Text != "network · net_status" {
		t.Fatalf("mcp step: %+v", c.Step)
	}

	// a simple question: answerable from a notification or the pet
	m.handleLine(p, []byte(`{"jsonrpc":"2.0","id":7,"method":"user-question/ask","params":{"requestId":"q-1","sessionId":"`+sid+`",
		"questions":[{"id":"theme","question":"Which color theme?","options":[{"label":"Light"},{"label":"Dark"}]}]}}`))
	c = attnChat(sid)
	if len(c.Waiting) != 1 || c.Waiting[0].Kind != attention.Question || strings.Join(c.Waiting[0].Options, ",") != "Light,Dark" {
		t.Fatalf("question: %+v", c.Waiting)
	}
	key := c.Waiting[0].ID
	if err := m.AnswerAttention(attention.Answer{Agent: attention.DSH, ChatID: sid, ItemID: key, Action: "answer", Answer: "Blue"}); err == nil {
		t.Fatal("an answer that is not an option was accepted")
	}
	if err := m.AnswerAttention(attention.Answer{Agent: attention.DSH, ChatID: sid, ItemID: key, Action: "answer", Answer: "Dark"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdin.String(), `"id":7`) || !strings.Contains(stdin.String(), `"selected":["Dark"]`) {
		t.Fatalf("reply to dsh: %s", stdin.String())
	}
	if c = attnChat(sid); len(c.Waiting) != 0 {
		t.Fatalf("answered item still waits: %+v", c.Waiting)
	}

	// a plan review: approve from outside
	stdin.Reset()
	m.handleLine(p, []byte(`{"jsonrpc":"2.0","id":8,"method":"user-question/ask","params":{"requestId":"q-2","sessionId":"`+sid+`",
		"questions":[{"id":"plan-review","header":"Plan review","question":"Approve this plan?","detail":"1. add multiply()","options":[{"label":"Approve"},{"label":"Keep planning"}],"intent":{"kind":"plan-review","approve":"Approve"}}]}}`))
	c = attnChat(sid)
	if len(c.Waiting) != 1 || c.Waiting[0].Kind != attention.Plan || c.Waiting[0].Text != "1. add multiply()" {
		t.Fatalf("plan: %+v", c.Waiting)
	}
	if err := m.AnswerAttention(attention.Answer{Agent: attention.DSH, ChatID: sid, ItemID: c.Waiting[0].ID, Action: "approve"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdin.String(), `"selected":["Approve"]`) {
		t.Fatalf("plan approval: %s", stdin.String())
	}

	// an approval
	stdin.Reset()
	m.handleLine(p, []byte(`{"jsonrpc":"2.0","id":9,"method":"approval/request","params":{"sessionId":"`+sid+`","toolName":"bash","reason":"outside the workspace","input":{"command":"rm -rf /tmp/x"}}}`))
	c = attnChat(sid)
	if len(c.Waiting) != 1 || c.Waiting[0].Kind != attention.Approval || c.Waiting[0].Text != "rm -rf /tmp/x" {
		t.Fatalf("approval: %+v", c.Waiting)
	}
	if err := m.AnswerAttention(attention.Answer{Agent: attention.DSH, ChatID: sid, ItemID: c.Waiting[0].ID, Action: "deny"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdin.String(), `"outcome":"rejected"`) {
		t.Fatalf("approval reply: %s", stdin.String())
	}

	// the end of the turn, with the last answer
	m.handleLine(p, dshEvent(sid, "assistant/message", `{"message":{"content":[{"type":"reasoning","text":"hmm"},{"type":"text","text":"Done: multiply() added."}]}}`))
	m.handleLine(p, dshEvent(sid, "turn/end", `{"turn":1,"reason":{"kind":"completed"}}`))
	if c = attnChat(sid); c.State != attention.Done || c.Final != "Done: multiply() added." {
		t.Fatalf("done: %+v", c)
	}
	m.handleLine(p, dshEvent(sid, "turn/start", `{"turn":2}`))
	m.handleLine(p, dshEvent(sid, "turn/end", `{"turn":2,"reason":{"kind":"error","error":{"message":"429 rate limited","code":"RATE_LIMIT"}}}`))
	if c = attnChat(sid); c.State != attention.Failed || c.Error != "429 rate limited" {
		t.Fatalf("failed: %+v", c)
	}

	// a subagent chat reports nothing of its own
	m.handleLine(p, dshEvent("child-uuid-1", "subagent/descriptor", `{"label":"counter"}`))
	m.handleLine(p, dshEvent("child-uuid-1", "turn/start", `{"turn":1}`))
	if attnChat("child-uuid-1") != nil {
		t.Fatal("a subagent chat in the feed")
	}

	// dsh exiting stops what was working
	m.handleLine(p, dshEvent(sid, "turn/start", `{"turn":3}`))
	close(p.exited)
	p.cmd = &exec.Cmd{}
	m.onExit(p)
	if c = attnChat(sid); c.State != attention.Stopped {
		t.Fatalf("after exit: %+v", c)
	}
}

func TestApprovals(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	call := func(method, body string) Approvals {
		t.Helper()
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest(method, "/api/dsh/approvals", strings.NewReader(body)))
		var out struct {
			Success   bool      `json:"success"`
			Error     string    `json:"error"`
			Approvals Approvals `json:"approvals"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.Success {
			t.Fatalf("%s %s: %s", method, body, rec.Body.String())
		}
		return out.Approvals
	}
	if a := call(http.MethodGet, ""); a.Default != ApprovalAsk || len(a.Sessions) != 0 {
		t.Fatalf("default: %+v", a)
	}
	call(http.MethodPost, `{"default":"edits"}`)
	call(http.MethodPost, `{"session_id":"session-a","mode":"full"}`)
	call(http.MethodPost, `{"session_id":"session-b","allow_tool":"bash"}`)
	a := call(http.MethodPost, `{"session_id":"session-b","allow_tool":"bash"}`)
	if a.Default != ApprovalEdits || a.Sessions["session-a"] != ApprovalFull || len(a.Allow["session-b"]) != 1 {
		t.Fatalf("after changes: %+v", a)
	}
	// the file the plugin reads
	var onDisk Approvals
	b, _ := os.ReadFile(m.l.approvalsFile())
	if json.Unmarshal(b, &onDisk) != nil || onDisk.Sessions["session-a"] != ApprovalFull || onDisk.Allow["session-b"][0] != "bash" {
		t.Fatalf("file: %s", b)
	}
	for _, bad := range []string{`{"default":"yolo"}`, `{"mode":"ask"}`, `{"session_id":"x","mode":"never"}`} {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/dsh/approvals", strings.NewReader(bad)))
		if !strings.Contains(rec.Body.String(), `"success":false`) {
			t.Fatalf("%s accepted: %s", bad, rec.Body.String())
		}
	}
	call(http.MethodPost, `{"session_id":"session-b","reset_allow":true}`)
	m.forgetApprovals([]string{"session-a"})
	if a := m.loadApprovals(); len(a.Sessions) != 0 || len(a.Allow) != 0 || a.Default != ApprovalEdits {
		t.Fatalf("after forget: %+v", a)
	}
	// the plugin has both hooks and reads this file
	for _, want := range []string{`ctx.on("tools/pre-execute"`, `ctx.on("agent/created"`, "ANTIGEM_DSH_APPROVALS", "recompose("} {
		if !strings.Contains(controlPluginJS, want) {
			t.Fatalf("plugin lacks %s", want)
		}
	}
}

func TestPluginListCache(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	rec := httptest.NewRecorder()
	if m.servePluginListCache(rec) {
		t.Fatal("served without a cache")
	}
	m.savePluginListCache(json.RawMessage(`{"bundles":[{"name":"x"}],"plugins":[]}`))
	rec = httptest.NewRecorder()
	if !m.servePluginListCache(rec) {
		t.Fatal("cache not served")
	}
	var out map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["cached"] != true || out["result"] == nil || out["managed"] == nil {
		t.Fatalf("answer: %v", out)
	}
	// another profile (browser access switched on): the old list is not shown
	cfg := m.cfg.load()
	cfg.Web = true
	if err := m.cfg.save(cfg); err != nil {
		t.Fatal(err)
	}
	if m.servePluginListCache(httptest.NewRecorder()) {
		t.Fatal("served for another profile")
	}
}

func TestMemoryTranscriptDropsToolPayloadsAndKeepsCursor(t *testing.T) {
	home := t.TempDir()
	m := NewManager(home, home, "")
	id := "session-mem"
	lines := []string{"{}"}
	for i := 0; i < 20; i++ {
		lines = append(lines, fmt.Sprintf(`{"type":"turn/start","seq":%d}`, i*3),
			fmt.Sprintf(`{"type":"user/message","seq":%d,"data":{"source":{"kind":"user"},"text":"hi"}}`, i*3+1),
			fmt.Sprintf(`{"type":"tool/result","seq":%d,"data":{"text":"%s"}}`, i*3+2, strings.Repeat("x", 4096)))
	}
	writeLog(t, filepath.Join(chatDir(home, id), "session.v4.jsonl.zstd"), lines, false)
	for _, before := range []int64{-1, 42} {
		page, err := m.readTranscript(context.Background(), id, 6, 4096, before, -1, true)
		if err != nil || len(page.Events) != 12 || !page.HasMore || (before < 0 && page.FirstSeq != 42) || (before > 0 && page.FirstSeq != 24) {
			t.Fatal(page, err)
		}
		for _, e := range page.Events {
			if !json.Valid(e) || bytes.Contains(e, []byte("tool/result")) {
				t.Fatal("wrong memory event")
			}
		}
	}
}
