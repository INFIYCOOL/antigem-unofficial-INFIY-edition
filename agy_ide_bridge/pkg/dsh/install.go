package dsh

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"gemini-server/pkg/cliutil"
)

const (
	npmPackage = "@deepseek-ai/dsh"
	// pinnedDshVersion is the dsh version tested on the phone (docs/dsh/01-study.md). Install and update install
	// exactly this one: the Android fixes touch dsh's dependencies, so a newer dsh is adopted only after the phone
	// checklist (docs/dsh/06-phases.md) passed with it.
	pinnedDshVersion = "0.2.2-rc.5"
	// pinnedSharpVersion is the sharp that dsh version uses (@deepseek-ai/dsh-attachment-local pins it). On Android
	// its WebAssembly build stands in for the native one, which has no Android build.
	pinnedSharpVersion = "0.35.5"
	// minNodeVersion is the pinned dsh's engines.node.
	minNodeVersion = "24.9.0"

	// installSpaceNeeded: the packages (~0.7 GB) plus pnpm's store while installing (Android copies files out of the
	// store: no hard links in app data).
	installSpaceNeeded = 1500 << 20
	// installedSize is what stays on disk after an install (measured 0.67 GB for 0.2.2-rc.5 on the phone).
	installedSize = 700 << 20
)

// installJob is the one install / update / remove that can run at a time; the app polls it.
type installJob struct {
	mu       sync.Mutex
	Kind     string
	Running  bool
	ExitCode *int
	Log      strings.Builder
	Started  time.Time
}

func (j *installJob) logf(format string, a ...interface{}) {
	j.mu.Lock()
	defer j.mu.Unlock()
	fmt.Fprintf(&j.Log, format+"\n", a...)
	// npm and apt can be chatty: keep the newest part
	if j.Log.Len() > 256<<10 {
		s := j.Log.String()
		j.Log.Reset()
		j.Log.WriteString("…\n" + s[len(s)-128<<10:])
	}
}

func (j *installJob) snapshot() map[string]interface{} {
	j.mu.Lock()
	defer j.mu.Unlock()
	return map[string]interface{}{"kind": j.Kind, "running": j.Running, "exit_code": j.ExitCode, "log": j.Log.String(), "started": j.Started}
}

// install installs the pinned dsh, or checks (and repairs) it again when it is already installed. A new version is
// installed next to the old one and only switched to once it is complete, fixed and checked: a failed update leaves
// the working version in place.
func (m *Manager) install(ctx context.Context, j *installJob) error {
	if m.android() && runtime.GOARCH != "arm64" {
		return fmt.Errorf("DeepSeek Harness is not supported on Android %s yet (only arm64 phones)", runtime.GOARCH)
	}
	node, err := m.ensureNode(ctx, j)
	if err != nil {
		return err
	}
	if err := m.writeRuntimeFiles(); err != nil {
		return err
	}
	pnpm := m.pnpmBin()
	if pnpm == "" {
		return errors.New("pnpm was not found: DeepSeek Harness is installed with pnpm (npm install -g pnpm)")
	}
	cur := m.l.installedVersion()
	if cur == pinnedDshVersion && pnpmInstalled(m.l.versionDir(cur)) {
		j.logf("DeepSeek Harness %s is installed; checking it again.", cur)
		dir := m.l.versionDir(cur)
		if m.android() {
			if err := m.applyAndroidFixes(j, dir); err != nil {
				return err
			}
		}
		if err := m.checkInstall(ctx, j, node, dir); err != nil {
			return err
		}
		m.afterInstall(j, node)
		return nil
	} else if cur == pinnedDshVersion {
		j.logf("DeepSeek Harness %s was installed with npm, which keeps a copy of a library under every package that "+
			"pins another version of it (slower start, more storage): installing it again with pnpm.", cur)
	} else if cur != "" {
		j.logf("Installed: DeepSeek Harness %s. Installing %s, the version AntiGem supports.", cur, pinnedDshVersion)
	}
	if err := m.checkSpace(); err != nil {
		return err
	}
	m.removePartials()

	stage := m.l.stageDir(pinnedDshVersion)
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(stage)
		}
		_ = os.RemoveAll(m.l.npmCache())
		_ = os.RemoveAll(m.l.pnpmStore())
		_ = os.RemoveAll(m.l.pnpmCache())
	}()
	if err := os.WriteFile(filepath.Join(stage, "package.json"), []byte(`{"name":"antigem-dsh","private":true}`+"\n"), 0o644); err != nil {
		return err
	}
	pkgs := []string{npmPackage + "@" + pinnedDshVersion}
	if m.android() {
		pkgs = append(pkgs, "@img/sharp-wasm32@"+pinnedSharpVersion)
	}
	j.logf("Installing DeepSeek Harness %s with pnpm: about %d MB in ~610 packages…", pinnedDshVersion, installedSize>>20)
	if err := m.pnpmAdd(ctx, j, pnpm, stage, pkgs...); err != nil {
		return err
	}
	if _, err := os.Stat(binJS(stage)); err != nil {
		return errors.New("pnpm finished, but dsh is missing from the install")
	}
	if m.android() {
		// the WebAssembly sharp has to match the sharp dsh uses
		if v := firstPackageVersion(stage, "sharp"); v != "" && v != pinnedSharpVersion {
			j.logf("dsh uses sharp %s: adding its WebAssembly build.", v)
			if err := m.pnpmAdd(ctx, j, pnpm, stage, "@img/sharp-wasm32@"+v); err != nil {
				return err
			}
		}
		if err := m.applyAndroidFixes(j, stage); err != nil {
			return err
		}
	}
	if err := m.checkInstall(ctx, j, node, stage); err != nil {
		return err
	}
	final := m.l.versionDir(pinnedDshVersion)
	if m.l.installedVersion() == pinnedDshVersion {
		// the folder in use is replaced (an npm install of this version redone with pnpm)
		m.Stop()
	}
	_ = os.RemoveAll(final)
	if err := os.Rename(stage, final); err != nil {
		return err
	}
	ok = true
	if err := m.l.switchCurrent(pinnedDshVersion); err != nil {
		return err
	}
	j.logf("Installed DeepSeek Harness %s.", pinnedDshVersion)
	m.afterInstall(j, node)
	m.pruneVersions(j)
	return nil
}

// ensureNode finds the Node.js dsh runs on and checks its version. On Android it installs Termux's nodejs (missing
// or too old), ripgrep and pnpm first.
func (m *Manager) ensureNode(ctx context.Context, j *installJob) (string, error) {
	if m.android() {
		if err := m.ensureTermuxPackages(ctx, j); err != nil {
			return "", err
		}
	}
	node := m.nodeBin()
	if node == "" {
		return "", fmt.Errorf("Node.js was not found: DeepSeek Harness needs Node.js %s or newer", minNodeVersion)
	}
	v := m.toolVersion(node)
	if !versionAtLeast(v, minNodeVersion) {
		return "", fmt.Errorf("Node.js %s (%s) is too old: DeepSeek Harness %s needs %s or newer", v, node, pinnedDshVersion, minNodeVersion)
	}
	j.logf("Node.js %s (%s)", v, node)
	return node, nil
}

// ensureTermuxPackages installs Termux's nodejs, ripgrep and pnpm when they are missing (or Node.js is too old).
func (m *Manager) ensureTermuxPackages(ctx context.Context, j *installJob) error {
	var need []string
	if node := m.nodeBin(); node == "" || !versionAtLeast(m.toolVersion(node), minNodeVersion) {
		need = append(need, "nodejs")
	}
	if m.ripgrepBin() == "" {
		need = append(need, "ripgrep")
	}
	if m.pnpmBin() == "" {
		need = append(need, "pnpm")
	}
	if len(need) == 0 {
		return nil
	}
	j.logf("Installing Termux packages: %s", strings.Join(need, ", "))
	err := cliutil.InstallTermuxPackages(m.termuxPrefix(), func(bin string, args ...string) error {
		return m.runLogged(ctx, j, "", bin, args...)
	}, need...)
	if err != nil {
		return fmt.Errorf("installing %s failed: %w", strings.Join(need, ", "), err)
	}
	return nil
}

// pnpmAdd installs packages into dir with pnpm, as dsh's own repository does. pnpm keeps each package version once
// (node_modules/.pnpm) and links it to every package that uses it. npm can hoist only one version of a library: dsh
// 0.2.2's 68 plugins pin zod 4.6.6 exactly, the MCP SDK takes the newer 4.6.7, so npm nested 67 copies of 4.6.6
// (half the disk, and dsh loaded 6,000 files at every start instead of 1,600).
//
// The layout settings are on the command line, so the user's own pnpm config cannot change what was tested; the
// store and metadata cache are in our folder and deleted after the install. Install scripts are not run: none is
// needed, and the ones in dsh's tree build things Android has no use for.
func (m *Manager) pnpmAdd(ctx context.Context, j *installJob, pnpm, dir string, pkgs ...string) error {
	args := append([]string{"add"}, pkgs...)
	args = append(args, "--ignore-scripts", "--ignore-workspace", "--reporter=append-only",
		"--config.store-dir="+m.l.pnpmStore(), "--config.cache-dir="+m.l.pnpmCache(),
		"--config.node-linker=isolated", "--config.hoist=true",
		"--config.auto-install-peers=true", "--config.strict-peer-dependencies=false")
	if m.android() {
		// Android refuses hard links in app data (SELinux); pnpm would find that out and copy anyway
		args = append(args, "--config.package-import-method=copy")
	}
	cmd := exec.CommandContext(ctx, pnpm, args...)
	cmd.Env = m.env()
	if err := m.runCmdLogged(j, cmd, dir); err != nil {
		return fmt.Errorf("pnpm install failed: %w", err)
	}
	return nil
}

// pnpmInstalled reports whether a version folder was installed with pnpm (installs before 2026-12-05 used npm).
func pnpmInstalled(dir string) bool {
	fi, err := os.Stat(filepath.Join(dir, "node_modules", ".pnpm"))
	return err == nil && fi.IsDir()
}

// checkSpace refuses an install that would fill the disk halfway through.
func (m *Manager) checkSpace() error {
	free := freeBytes(m.l.root)
	if free == 0 || free >= installSpaceNeeded {
		return nil
	}
	return fmt.Errorf("installing DeepSeek Harness needs about %.1f GB of free space (%.1f GB stay installed); %.1f GB are free",
		gb(installSpaceNeeded), gb(installedSize), gb(free))
}

func gb(n uint64) float64 { return float64(n) / (1 << 30) }

// removePartials deletes what an interrupted install left behind.
func (m *Manager) removePartials() {
	entries, _ := os.ReadDir(m.l.versionsDir())
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") && strings.HasSuffix(e.Name(), ".partial") {
			_ = os.RemoveAll(filepath.Join(m.l.versionsDir(), e.Name()))
		}
	}
	_ = os.Remove(m.l.current() + ".new")
}

// pruneVersions deletes every version but the current one (each is ~1.1 GB).
func (m *Manager) pruneVersions(j *installJob) {
	cur := m.l.installedVersion()
	entries, _ := os.ReadDir(m.l.versionsDir())
	for _, e := range entries {
		if e.Name() == cur {
			continue
		}
		if err := os.RemoveAll(filepath.Join(m.l.versionsDir(), e.Name())); err == nil && !strings.HasPrefix(e.Name(), ".") {
			j.logf("Removed the previous version %s.", e.Name())
		}
	}
}

// afterInstall writes the terminal launcher and restarts a running dsh on its next use.
func (m *Manager) afterInstall(j *installJob, node string) {
	if !m.ownLauncher() {
		j.logf("Kept your own %s (the app's dsh is in %s).", m.launcherPath(), m.l.current())
	} else if err := writeFileAtomic(m.launcherPath(), []byte(m.launcherScript(node)), 0o755); err != nil {
		j.logf("Could not write the dsh terminal command: %v", err)
	} else {
		j.logf("Terminal command: %s", m.launcherPath())
	}
	if m.Running() {
		j.logf("DeepSeek Harness restarts on its next use.")
		m.Stop()
	}
}

func (m *Manager) dshHomeDir() string { return filepath.Join(m.HomeDir, ".dsh") }

func (m *Manager) uninstallTargets() (info cliutil.UninstallInfo, binPaths []string, dataPaths []string) {
	prefix := m.termuxPrefix()
	installed := m.Installed()
	rawData := []string{m.dshHomeDir(), m.l.configFile(), m.l.metaFile()}
	dataPaths = cliutil.DedupExisting(rawData)

	info = cliutil.UninstallInfo{
		Success:   true,
		Installed: installed,
		Method:    "files",
		DataBytes: cliutil.TotalSize(dataPaths),
		DataPaths: cliutil.DisplayPaths(m.HomeDir, prefix, dataPaths),
	}
	if !installed {
		info.CanUninstall = false
		info.Reason = "DeepSeek Harness is not installed."
		return info, nil, dataPaths
	}
	if m.BinPath != "" {
		info.CanUninstall = false
		info.Reason = fmt.Sprintf("DeepSeek Harness uses --dsh-bin (%s); remove that installation manually.", m.BinPath)
		return info, nil, dataPaths
	}

	rawBins := []string{
		m.l.versionsDir(),
		m.l.current(),
		m.l.current() + ".new",
		m.l.rtDir(),
		m.l.npmCache(),
		m.l.pnpmStore(),
		m.l.pnpmCache(),
	}
	if m.ownLauncher() && cliutil.Exists(m.launcherPath()) {
		rawBins = append(rawBins, m.launcherPath())
	}
	binPaths = cliutil.DedupExisting(rawBins)
	info.CanUninstall = true
	info.BinaryBytes = cliutil.TotalSize(binPaths)
	// Show the clean root folder (~/.local/share/dsh) + launcher in the UI summary instead of every internal cache dir.
	var displayBins []string
	if cliutil.Exists(m.l.root) {
		displayBins = append(displayBins, m.l.root)
	}
	if m.ownLauncher() && cliutil.Exists(m.launcherPath()) {
		displayBins = append(displayBins, m.launcherPath())
	}
	info.BinaryPaths = cliutil.DisplayPaths(m.HomeDir, prefix, displayBins)
	return info, binPaths, dataPaths
}

// remove deletes what the installer put in place. dsh's chats (~/.dsh) and settings (provider keys, chat titles)
// stay unless deleteData (deletes both ~/.dsh and settings) or deleteSettings (deletes settings only) is set.
func (m *Manager) remove(j *installJob, deleteData, deleteSettings bool) error {
	if m.BinPath != "" {
		return fmt.Errorf("the bridge uses --dsh-bin (%s); remove that installation manually", m.BinPath)
	}
	prefix := m.termuxPrefix()
	j.logf("Stopping DeepSeek Harness…")
	m.Stop()

	var freed int64
	if m.ownLauncher() && cliutil.Exists(m.launcherPath()) {
		sz := cliutil.PathSize(m.launcherPath())
		if err := cliutil.SafeRemoveFile(m.HomeDir, prefix, m.launcherPath()); err != nil {
			return err
		}
		freed += sz
		j.logf("Removed %s (%s)", cliutil.DisplayPath(m.HomeDir, prefix, m.launcherPath()), cliutil.FormatBytes(sz))
	}
	paths := []string{m.l.current(), m.l.current() + ".new", m.l.versionsDir(), m.l.npmCache(), m.l.pnpmStore(), m.l.pnpmCache(), m.l.rtDir()}
	for _, p := range paths {
		if !cliutil.Exists(p) {
			continue
		}
		sz := cliutil.PathSize(p)
		if err := cliutil.SafeRemoveAll(m.HomeDir, prefix, p); err != nil {
			return err
		}
		freed += sz
	}
	if deleteData || deleteSettings {
		for _, p := range []string{m.l.configFile(), m.l.metaFile()} {
			if !cliutil.Exists(p) {
				continue
			}
			sz := cliutil.PathSize(p)
			if err := cliutil.SafeRemoveFile(m.HomeDir, prefix, p); err != nil {
				return err
			}
			freed += sz
			j.logf("Removed %s (%s)", cliutil.DisplayPath(m.HomeDir, prefix, p), cliutil.FormatBytes(sz))
		}
	}
	_ = os.Remove(m.l.root) // only when nothing is left in it
	if deleteData {
		dshHome := m.dshHomeDir()
		if cliutil.Exists(dshHome) {
			sz := cliutil.PathSize(dshHome)
			if err := cliutil.SafeRemoveAll(m.HomeDir, prefix, dshHome); err != nil {
				return fmt.Errorf("could not remove %s: %w", cliutil.DisplayPath(m.HomeDir, prefix, dshHome), err)
			}
			freed += sz
			j.logf("Removed %s (%s)", cliutil.DisplayPath(m.HomeDir, prefix, dshHome), cliutil.FormatBytes(sz))
		}
		j.logf("Uninstalled DeepSeek Harness and deleted its chats, settings, and keys (~%s freed).", cliutil.FormatBytes(freed))
	} else {
		j.logf("Removed DeepSeek Harness (~%s freed). Your dsh chats (~/.dsh) were kept.", cliutil.FormatBytes(freed))
		if !deleteSettings {
			if _, err := os.Stat(m.l.configFile()); err == nil {
				j.logf("Kept your DeepSeek Harness settings and API keys.")
			}
		}
	}
	if m.android() {
		j.logf("Termux's nodejs, ripgrep and pnpm packages stay installed (other tools may use them).")
	}
	return nil
}

// --- the Android fixes ---------------------------------------------------------------------------

// androidFix replaces one small file of a dsh dependency that has no Android build with a JavaScript version. The
// original has to export exactly what the replacement exports: when a dsh version changes that, the version is
// refused instead of being installed broken.
type androidFix struct {
	name    string
	pkg     string // package name (folder under node_modules)
	file    string // file inside the package
	content string
}

var androidFixes = []androidFix{
	{name: "Node internals without the native addon", pkg: "node-addon-require-builtin", file: "lib/index.js", content: requireBuiltinJS},
	{name: "chat file lock", pkg: "@deepseek-ai/node-addon-system", file: "lib/flock.js", content: flockJS},
}

// requireBuiltinJS: node-addon-require-builtin reaches Node's internal modules through a native addon, which has no
// Android build. Node runs dsh with --expose-internals, so require() reaches the same modules.
const requireBuiltinJS = `"use strict";
// Written by AntiGem's bridge: node-addon-require-builtin without its native addon (no Android build). dsh runs
// with node --expose-internals, so require() reaches the same internal modules.
Object.defineProperty(exports, "__esModule", { value: true });
const { createRequire } = require("node:module");
const load = createRequire(__filename);
function requireBuiltin(moduleId) {
    return load(moduleId);
}
function isAllowedInternalId(moduleId) {
    return typeof moduleId === "string" && moduleId.startsWith("internal/");
}
function getBindingInfo() {
    return Object.freeze({ mode: "js", product: "require-builtin", backend: "expose-internals", abi: process.versions.modules, bindingPath: __filename, bindingSource: "antigem" });
}
exports.requireBuiltin = requireBuiltin;
exports.isAllowedInternalId = isAllowedInternalId;
exports.getBindingInfo = getBindingInfo;
exports.default = {
    requireBuiltin,
    isAllowedInternalId,
    getBindingInfo,
};
`

// flockJS: @deepseek-ai/node-addon-system's POSIX flock has no Android build, so saving a chat failed. Only the
// bridge's one dsh process uses a chat folder, so the lock is not needed there.
const flockJS = `// Written by AntiGem's bridge: @deepseek-ai/node-addon-system's flock has no Android build. Only the bridge's
// one dsh process uses a chat folder, so the lock is not needed there.
export async function tryLockExclusive(fd) {}
`

func unsupportedOnAndroid(format string, a ...interface{}) error {
	return fmt.Errorf("DeepSeek Harness %s is not supported on Android yet: %s", pinnedDshVersion, fmt.Sprintf(format, a...))
}

// applyAndroidFixes replaces the files every copy of the fixed packages has, and points dsh's ripgrep at Termux's.
func (m *Manager) applyAndroidFixes(j *installJob, dir string) error {
	for _, f := range androidFixes {
		copies := packageCopies(dir, f.pkg)
		if len(copies) == 0 {
			return unsupportedOnAndroid("%s is missing from it", f.pkg)
		}
		for _, pkgDir := range copies {
			if err := f.apply(pkgDir); err != nil {
				return unsupportedOnAndroid("%v", err)
			}
		}
		j.logf("Android fix: %s.", f.name)
	}
	rg := m.ripgrepBin()
	if rg == "" {
		return errors.New("Termux's ripgrep is missing (pkg install ripgrep)")
	}
	if err := linkRipgrep(dir, rg); err != nil {
		return err
	}
	j.logf("Android fix: Termux's ripgrep for the grep and glob tools.")
	return nil
}

func (f androidFix) apply(pkgDir string) error {
	path := filepath.Join(pkgDir, filepath.FromSlash(f.file))
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%s/%s is missing", f.pkg, f.file)
	}
	if string(b) == f.content {
		return nil
	}
	got, want := exportedNames(string(b)), exportedNames(f.content)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		return fmt.Errorf("%s/%s changed: it exports [%s], AntiGem's replacement [%s]", f.pkg, f.file, strings.Join(got, ", "), strings.Join(want, ", "))
	}
	return writeFileAtomic(path, []byte(f.content), 0o644)
}

var (
	cjsExportRe     = regexp.MustCompile(`\bexports\.([A-Za-z_$][\w$]*)\s*=[^=]`)
	cjsModuleRe     = regexp.MustCompile(`\bmodule\.exports\s*=[^=]`)
	esmDeclExportRe = regexp.MustCompile(`\bexport\s+(?:async\s+)?(?:function\s*\*?|const|let|var|class)\s*([A-Za-z_$][\w$]*)`)
	esmListExportRe = regexp.MustCompile(`\bexport\s*\{([^}]*)\}`)
	esmOtherRe      = regexp.MustCompile(`\bexport\s+(default\b|\*)`)
)

// exportedNames lists what a small CommonJS or ES module file exports (sorted), to compare a dsh file with the
// replacement written over it.
func exportedNames(js string) []string {
	set := map[string]bool{}
	for _, mm := range cjsExportRe.FindAllStringSubmatch(js, -1) {
		set[mm[1]] = true
	}
	if cjsModuleRe.MatchString(js) {
		set["module.exports"] = true
	}
	for _, mm := range esmDeclExportRe.FindAllStringSubmatch(js, -1) {
		set[mm[1]] = true
	}
	for _, mm := range esmListExportRe.FindAllStringSubmatch(js, -1) {
		for _, part := range strings.Split(mm[1], ",") {
			f := strings.Fields(part)
			if len(f) > 0 {
				set[f[len(f)-1]] = true // "a as b" exports b
			}
		}
	}
	for _, mm := range esmOtherRe.FindAllStringSubmatch(js, -1) {
		set[mm[1]] = true
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// packageCopies finds every installed copy of a package (real folders, each once): pnpm keeps each version in
// node_modules/.pnpm/<name@version…>/node_modules/<name>; npm (installs before pnpm) may nest a second version under a
// dependent, which its own record of the tree lists.
func packageCopies(dir, pkg string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		real, err := filepath.EvalSymlinks(p)
		if err != nil || seen[real] {
			return
		}
		if fi, err := os.Stat(filepath.Join(real, "package.json")); err == nil && !fi.IsDir() {
			seen[real] = true
			out = append(out, real)
		}
	}
	add(filepath.Join(dir, "node_modules", filepath.FromSlash(pkg)))
	store := filepath.Join(dir, "node_modules", ".pnpm")
	if entries, err := os.ReadDir(store); err == nil {
		for _, e := range entries {
			if e.IsDir() && e.Name() != "node_modules" {
				add(filepath.Join(store, e.Name(), "node_modules", filepath.FromSlash(pkg)))
			}
		}
	}
	var lock struct {
		Packages map[string]json.RawMessage `json:"packages"`
	}
	if b, err := os.ReadFile(filepath.Join(dir, "node_modules", ".package-lock.json")); err == nil && json.Unmarshal(b, &lock) == nil {
		keys := make([]string, 0, len(lock.Packages))
		for k := range lock.Packages {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if k == "node_modules/"+pkg || strings.HasSuffix(k, "/node_modules/"+pkg) {
				add(filepath.Join(dir, filepath.FromSlash(k)))
			}
		}
	}
	return out
}

// firstPackageVersion is the version of the first installed copy of a package ("" when there is none).
func firstPackageVersion(dir, pkg string) string {
	if copies := packageCopies(dir, pkg); len(copies) > 0 {
		return packageVersion(copies[0])
	}
	return ""
}

// packageVersion is the version in a package folder's package.json ("" when unreadable).
func packageVersion(pkgDir string) string {
	var p struct {
		Version string `json:"version"`
	}
	b, err := os.ReadFile(filepath.Join(pkgDir, "package.json"))
	if err != nil || json.Unmarshal(b, &p) != nil {
		return ""
	}
	return p.Version
}

// nodeArch is Node's process.arch for this build.
func nodeArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	case "386":
		return "ia32"
	}
	return runtime.GOARCH
}

// linkRipgrep adds the package @vscode/ripgrep looks for on this platform (`@vscode/ripgrep-android-<arch>`, which
// npm has no build of) with bin/rg linked to Termux's ripgrep (rg). It goes at the top of node_modules, where
// @vscode/ripgrep's require.resolve reaches it from its own folder in both layouts.
func linkRipgrep(dir, rg string) error {
	name := "ripgrep-android-" + nodeArch()
	pkgDir := filepath.Join(dir, "node_modules", "@vscode", name)
	version := firstPackageVersion(dir, "@vscode/ripgrep")
	if version == "" {
		version = "0.0.0"
	}
	if err := os.RemoveAll(pkgDir); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(pkgDir, "bin"), 0o755); err != nil {
		return err
	}
	manifest, _ := json.MarshalIndent(map[string]string{
		"name":        "@vscode/" + name,
		"version":     version,
		"description": "Termux's ripgrep for DeepSeek Harness (written by AntiGem's bridge)",
	}, "", "  ")
	if err := os.WriteFile(filepath.Join(pkgDir, "package.json"), append(manifest, '\n'), 0o644); err != nil {
		return err
	}
	return os.Symlink(rg, filepath.Join(pkgDir, "bin", "rg"))
}

// --- checking an install -------------------------------------------------------------------------

// installChecks are the checks antigem-check.cjs runs, with what each one means for the user.
var installChecks = []struct{ name, label string }{
	{"node-internals", "Node internals"},
	{"file-lock", "chat file lock"},
	{"hard-links", "saving chats"},
	{"folder-sync", "saving pictures"},
	{"ripgrep", "grep and glob tools (ripgrep)"},
	{"images", "pictures (sharp)"},
}

// checkInstall runs the install check and `dsh --version` in a version folder; any failure refuses the version.
func (m *Manager) checkInstall(ctx context.Context, j *installJob, node, dir string) error {
	j.logf("Checking it on this device…")
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, node, "--expose-internals", "--require", m.l.preload(), m.l.checkScript(), dir)
	cmd.Dir = dir
	cmd.Env = m.env()
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, n: 16 << 10}
	out, runErr := cmd.Output()
	results := map[string]struct {
		ok     bool
		detail string
	}{}
	for _, line := range strings.Split(string(out), "\n") {
		var r struct {
			Name   string `json:"name"`
			OK     bool   `json:"ok"`
			Detail string `json:"detail"`
		}
		if json.Unmarshal([]byte(line), &r) == nil && r.Name != "" {
			results[r.Name] = struct {
				ok     bool
				detail string
			}{r.OK, r.Detail}
		}
	}
	var failed []string
	for _, c := range installChecks {
		r, ran := results[c.name]
		switch {
		case !ran:
			failed = append(failed, c.label)
			j.logf("  ✗ %s: did not run", c.label)
		case !r.ok:
			failed = append(failed, c.label)
			j.logf("  ✗ %s: %s", c.label, r.detail)
		default:
			j.logf("  ✓ %s: %s", c.label, r.detail)
		}
	}
	if len(failed) > 0 {
		if runErr != nil {
			if s := strings.TrimSpace(stderr.String()); s != "" {
				j.logf("%s", truncate(s, 2000))
			}
		}
		return fmt.Errorf("DeepSeek Harness %s does not work on this device yet (%s)", pinnedDshVersion, strings.Join(failed, ", "))
	}

	cmd = exec.CommandContext(cctx, node, m.dshArgs(dir, "--version")...)
	cmd.Dir = m.HomeDir
	cmd.Env = m.env()
	vout, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("dsh does not start: %v: %s", err, truncate(strings.TrimSpace(string(vout)), 1000))
	}
	j.logf("  ✓ dsh --version: %s", truncate(strings.TrimSpace(string(vout)), 200))
	return nil
}

// --- running commands ----------------------------------------------------------------------------

// runLogged runs bin in dir ("" = home), copying its output into the job log.
func (m *Manager) runLogged(ctx context.Context, j *installJob, dir, bin string, args ...string) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(m.env(), "DEBIAN_FRONTEND=noninteractive")
	return m.runCmdLogged(j, cmd, dir)
}

func (m *Manager) runCmdLogged(j *installJob, cmd *exec.Cmd, dir string) error {
	if dir == "" {
		dir = m.HomeDir
	}
	cmd.Dir = dir
	j.logf("$ %s", strings.Join(displayArgs(cmd.Args), " "))
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		// progress lines redraw with \r: keep the last state
		line := sc.Text()
		if i := strings.LastIndexByte(strings.TrimRight(line, "\r"), '\r'); i >= 0 {
			line = line[i+1:]
		}
		if line = strings.TrimSpace(line); line != "" {
			j.logf("  %s", line)
		}
	}
	return cmd.Wait()
}

// displayArgs shortens the command for the log (node + npm-cli.js → npm).
func displayArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i, a := range args {
		switch {
		case strings.HasSuffix(a, "npm-cli.js"):
			out = []string{"npm"}
		case i == 0:
			out = append(out, filepath.Base(a))
		default:
			out = append(out, a)
		}
	}
	return out
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n <= 0 {
		return len(p), nil
	}
	q := p
	if len(q) > l.n {
		q = q[:l.n]
	}
	l.n -= len(q)
	_, err := l.w.Write(q)
	return len(p), err
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
