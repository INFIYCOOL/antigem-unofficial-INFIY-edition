package codex

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"gemini-server/pkg/cliutil"
)

// Installing Codex from the app:
//   - native Termux: the Termux package and its OpenSSL runtime (`pkg install openssl codex`);
//   - Linux (the phone's rooted Ubuntu chroot, a server) and macOS: Codex's own installer
//     (chatgpt.com/codex/install.sh). It installs the whole package (codex, its ripgrep, its bwrap sandbox, the exec
//     server, the code-mode host) into ~/.codex/packages/standalone with ~/.local/bin/codex linked to it (on macOS
//     ~/.local/bin/codex-code-mode-host too), checked against the release's sha256. A copy installed that way is
//     updated with `codex update`;
//   - when the installer cannot run, and elsewhere (proot Ubuntu): the binary from the latest GitHub release, checked
//     against the release's sha256, into ~/.local/bin/codex, with the release's code-mode host next to it as
//     ~/.local/bin/codex-code-mode-host (Codex runs every shell command through it and looks for it there; without it
//     a chat's commands fail with "failed to spawn code-mode host").

const latestReleaseURL = "https://api.github.com/repos/openai/codex/releases/latest"

// A release member is written straight to disk as a binary. A tar header can declare an arbitrarily large size inside
// a small gzip stream, so the copy is capped: 2 GB leaves ample headroom above the real binary (~285 MB) while turning
// a gzip/tar bomb or corrupted download into an error instead of a full disk.
const maxBinaryBytes = 2 << 30

// officialInstallerURL is Codex's own installer script (releases.openai.com, GitHub Releases as its fallback).
const officialInstallerURL = "https://chatgpt.com/codex/install.sh"

// installJob is the one install / update that can run at a time; the app polls it.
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
}

func (j *installJob) snapshot() map[string]interface{} {
	j.mu.Lock()
	defer j.mu.Unlock()
	return map[string]interface{}{"kind": j.Kind, "running": j.Running, "exit_code": j.ExitCode, "log": j.Log.String(), "started": j.Started}
}

func (m *Manager) install(ctx context.Context, j *installJob, update bool) error {
	if m.termuxNative() {
		if err := m.installTermuxPackage(ctx, j); err != nil {
			return err
		}
		m.afterInstall(j)
		return nil
	}
	if update {
		if bin, err := m.ResolveBinary(); err == nil {
			if real, err := filepath.EvalSymlinks(bin); err == nil && strings.Contains(real, filepath.Join(".codex", "packages")) {
				err := m.runLogged(ctx, j, bin, "update")
				if err == nil {
					m.afterInstall(j)
					return nil
				}
				if !officialInstallerOS() {
					return err
				}
				// the installer installs the latest version as well
				j.logf("`codex update` did not work (%v): running Codex's installer instead", err)
			}
		}
	}
	// a plain ~/.local/bin/codex from an earlier GitHub install (no code-mode host) is replaced by the package here
	if officialInstallerOS() {
		err := m.installOfficial(ctx, j)
		if err == nil {
			m.afterInstall(j)
			return nil
		}
		if ctx.Err() != nil {
			return err
		}
		j.logf("Codex's installer did not work (%v): installing the binary from GitHub instead", err)
	}
	return m.installRelease(ctx, j, update)
}

// officialInstallerOS: Codex's installer supports Linux and macOS (the installer itself picks the build).
func officialInstallerOS() bool {
	return runtime.GOOS == "linux" || runtime.GOOS == "darwin"
}

// installOfficial runs Codex's own installer (downloaded first, so a cut download is never run half) without
// prompts, then checks that ~/.local/bin/codex starts. A plain binary there from an earlier GitHub install is moved
// aside for it, and put back when the installer fails.
func (m *Manager) installOfficial(ctx context.Context, j *installJob) error {
	sh, err := exec.LookPath("sh")
	if err != nil {
		return errors.New("no sh")
	}
	_, curlErr := exec.LookPath("curl")
	_, wgetErr := exec.LookPath("wget")
	if curlErr != nil && wgetErr != nil {
		return errors.New("it needs curl or wget (sudo apt install curl)")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, officialInstallerURL, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("could not download the installer: %w", err)
	}
	script, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	resp.Body.Close()
	if err != nil {
		return fmt.Errorf("could not download the installer: %w", err)
	}
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(string(script), "#!") {
		return fmt.Errorf("could not download the installer (HTTP %d)", resp.StatusCode)
	}
	tmp, err := os.CreateTemp("", "codex-install-*.sh")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(script); err != nil {
		tmp.Close()
		return err
	}
	tmp.Close()

	binDir := filepath.Join(m.HomeDir, ".local", "bin")
	dest := filepath.Join(binDir, "codex")
	// a plain file (the GitHub binary) is replaced by the installer's link; keep it until the installer succeeded
	var aside string
	if fi, err := os.Lstat(dest); err == nil && fi.Mode().IsRegular() {
		aside = dest + ".before-installer"
		if err := os.Rename(dest, aside); err != nil {
			return err
		}
	}
	restore := func() {
		if aside == "" {
			return
		}
		if _, err := os.Lstat(dest); err != nil {
			os.Rename(aside, dest)
		}
	}

	j.logf("Running Codex's installer (%s)", officialInstallerURL)
	err = m.runLoggedEnv(ctx, j, []string{
		"CODEX_NON_INTERACTIVE=1",
		"CODEX_INSTALL_DIR=" + binDir,
		"HOME=" + m.HomeDir,
	}, sh, tmp.Name())
	if err != nil {
		restore()
		return err
	}
	m.verMu.Lock()
	m.version = ""
	m.verMu.Unlock()
	if v := m.Version(dest); v == "" {
		restore()
		return fmt.Errorf("the installer finished, but %s does not start on this device", dest)
	}
	if aside != "" {
		os.Remove(aside)
	}
	return nil
}

// runLogged runs a command and copies its output into the job log line by line.
func (m *Manager) runLogged(ctx context.Context, j *installJob, bin string, args ...string) error {
	return m.runLoggedEnv(ctx, j, nil, bin, args...)
}

// runLoggedEnv is runLogged with [env] added to the command's environment.
func (m *Manager) runLoggedEnv(ctx context.Context, j *installJob, env []string, bin string, args ...string) error {
	j.logf("$ %s %s", filepath.Base(bin), strings.Join(args, " "))
	cmd := m.command(ctx, bin, args...)
	cmd.Env = append(cmd.Env, "DEBIAN_FRONTEND=noninteractive")
	cmd.Env = append(cmd.Env, env...)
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
		j.logf("%s", sc.Text())
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("%s failed: %w", filepath.Base(bin), err)
	}
	return nil
}

func (m *Manager) installTermuxPackage(ctx context.Context, j *installJob) error {
	// Codex's unversioned openssl dependency can leave an older libssl installed
	// when the binary needs a new major version. Request both in one transaction.
	return cliutil.InstallTermuxPackages(m.termuxPrefix(), func(bin string, args ...string) error {
		return m.runLogged(ctx, j, bin, args...)
	}, "openssl", "codex")
}

// afterInstall forgets the cached version and restarts a running app-server on its next use.
func (m *Manager) afterInstall(j *installJob) {
	m.verMu.Lock()
	m.version = ""
	m.verMu.Unlock()
	if bin, err := m.ResolveBinary(); err == nil {
		if v := m.Version(bin); v != "" {
			j.logf("Codex %s at %s", v, bin)
		}
	}
	if m.Running() {
		j.logf("Restarting the Codex server…")
		m.Stop()
	}
}

func releaseTarget() (string, error) {
	switch runtime.GOOS {
	case "darwin":
		switch runtime.GOARCH {
		case "arm64":
			return "aarch64-apple-darwin", nil
		case "amd64":
			return "x86_64-apple-darwin", nil
		}
		return "", fmt.Errorf("Codex has no macOS build for %s", runtime.GOARCH)
	case "windows":
		// the Windows release is a zipped .exe, not the tar.gz this installs
		return "", errors.New("installing Codex from the app is not supported on windows (install it with `npm install -g @openai/codex`, then restart the server)")
	}
	switch runtime.GOARCH {
	case "arm64":
		return "aarch64-unknown-linux-musl", nil
	case "amd64":
		return "x86_64-unknown-linux-musl", nil
	}
	return "", fmt.Errorf("Codex has no Linux build for %s", runtime.GOARCH)
}

// releaseAsset is one file of a GitHub release.
type releaseAsset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

// codeModeHostName is the helper Codex runs every shell command through; Codex looks for it next to its binary.
const codeModeHostName = "codex-code-mode-host"

func (m *Manager) installRelease(ctx context.Context, j *installJob, update bool) error {
	target, err := releaseTarget()
	if err != nil {
		return err
	}
	j.logf("Platform: %s", target)
	var rel struct {
		TagName string         `json:"tag_name"`
		Assets  []releaseAsset `json:"assets"`
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestReleaseURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("could not get the latest release: %w", err)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&rel)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || err != nil {
		return fmt.Errorf("could not get the latest release (HTTP %d)", resp.StatusCode)
	}
	version := strings.TrimPrefix(rel.TagName, "rust-v")
	j.logf("Latest version: %s", version)
	findAsset := func(name string) *releaseAsset {
		for i := range rel.Assets {
			if rel.Assets[i].Name == name {
				return &rel.Assets[i]
			}
		}
		return nil
	}
	destDir := filepath.Join(m.HomeDir, ".local", "bin")
	dest := filepath.Join(destDir, "codex")
	hostDest := filepath.Join(destDir, codeModeHostName)
	// a release without the host (an older one) installs codex alone, as before
	hostAsset := findAsset(codeModeHostName + "-" + target + ".tar.gz")
	if update {
		if bin, err := m.ResolveBinary(); err == nil {
			if cur := m.Version(bin); cur == version {
				if hostAsset == nil || bin != dest || isExecutable(hostDest) {
					j.logf("Codex %s is already the latest version.", cur)
					return nil
				}
				// the latest codex, installed here earlier without its code-mode host: add the host only
				j.logf("Codex %s is the latest version, but %s is missing", cur, hostDest)
				if err := m.installHost(ctx, j, hostAsset, target, destDir, hostDest); err != nil {
					return err
				}
				m.afterInstall(j)
				return nil
			} else if cur != "" {
				j.logf("Installed: %s", cur)
			}
		}
	}
	name := "codex-" + target + ".tar.gz"
	asset := findAsset(name)
	if asset == nil {
		return fmt.Errorf("the release has no %s", name)
	}
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return err
	}
	tmp := dest + ".new"
	if err := m.downloadMember(ctx, j, asset, destDir, "codex-"+target, tmp); err != nil {
		return err
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		// the new binary must start before it replaces the installed one (a desktop keeps a working Codex)
		if v := m.Version(tmp); v == "" {
			os.Remove(tmp)
			return fmt.Errorf("the downloaded Codex does not start on this device (%s is unchanged)", dest)
		}
	}
	// the host is fetched before codex is replaced, so a failed host download leaves the installed Codex as it was
	hostTmp := hostDest + ".new"
	if hostAsset != nil {
		if err := m.downloadMember(ctx, j, hostAsset, destDir, codeModeHostName+"-"+target, hostTmp); err != nil {
			os.Remove(tmp)
			return fmt.Errorf("could not download Codex's code-mode host (%s is unchanged): %w", dest, err)
		}
	} else {
		j.logf("The release has no %s-%s.tar.gz: installing codex alone", codeModeHostName, target)
	}
	// a running app-server keeps its (old, now unlinked) binary until it restarts
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		os.Remove(hostTmp)
		return err
	}
	if hostAsset != nil {
		// replaces a link the installer left there as well
		if err := os.Rename(hostTmp, hostDest); err != nil {
			os.Remove(hostTmp)
			return fmt.Errorf("installed %s, but not its code-mode host: %w", dest, err)
		}
		j.logf("Installed %s", hostDest)
	}
	m.verMu.Lock()
	m.version = ""
	m.verMu.Unlock()
	if v := m.Version(dest); v == "" {
		return fmt.Errorf("installed %s, but it does not start on this device", dest)
	}
	m.afterInstall(j)
	return nil
}

// installHost downloads the release's code-mode host into [hostDest] (next to an installed codex).
func (m *Manager) installHost(ctx context.Context, j *installJob, asset *releaseAsset, target, destDir, hostDest string) error {
	tmp := hostDest + ".new"
	if err := m.downloadMember(ctx, j, asset, destDir, codeModeHostName+"-"+target, tmp); err != nil {
		return fmt.Errorf("could not download Codex's code-mode host: %w", err)
	}
	if err := os.Rename(tmp, hostDest); err != nil {
		os.Remove(tmp)
		return err
	}
	j.logf("Installed %s", hostDest)
	return nil
}

// downloadMember downloads a release's .tar.gz into [destDir], checks it against the release's sha256 and writes its
// file named [member] to [out] (mode 0755). [out] is removed when this fails.
func (m *Manager) downloadMember(ctx context.Context, j *installJob, asset *releaseAsset, destDir, member, out string) error {
	j.logf("Downloading %s", asset.URL)
	dlReq, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	if err != nil {
		return err
	}
	dl, err := http.DefaultClient.Do(dlReq)
	if err != nil {
		return err
	}
	defer dl.Body.Close()
	if dl.StatusCode != http.StatusOK {
		return fmt.Errorf("download: HTTP %d", dl.StatusCode)
	}
	tgz, err := os.CreateTemp(destDir, ".codex-download-*.tgz")
	if err != nil {
		return err
	}
	defer os.Remove(tgz.Name())
	defer tgz.Close()
	h := sha256.New()
	var done int64
	total := dl.ContentLength
	buf := make([]byte, 256<<10)
	lastReport := time.Now()
	for {
		n, rerr := dl.Body.Read(buf)
		if n > 0 {
			if _, werr := tgz.Write(buf[:n]); werr != nil {
				return werr
			}
			h.Write(buf[:n])
			done += int64(n)
			if time.Since(lastReport) > 2*time.Second {
				lastReport = time.Now()
				if total > 0 {
					j.logf("  %d / %d MB", done>>20, total>>20)
				} else {
					j.logf("  %d MB", done>>20)
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fmt.Errorf("download: %w", rerr)
		}
	}
	j.logf("Downloaded %d MB", done>>20)
	if want := strings.TrimPrefix(asset.Digest, "sha256:"); want != "" && want != asset.Digest {
		if got := hex.EncodeToString(h.Sum(nil)); got != want {
			return errors.New("the download does not match the release's checksum")
		}
		j.logf("Checksum OK")
	}

	if _, err := tgz.Seek(0, io.SeekStart); err != nil {
		return err
	}
	gz, err := gzip.NewReader(tgz)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if filepath.Base(hdr.Name) != member {
			continue
		}
		f, err := os.OpenFile(out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0755)
		if err != nil {
			return err
		}
		written, err := io.Copy(f, io.LimitReader(tr, maxBinaryBytes+1))
		if err != nil {
			f.Close()
			os.Remove(out)
			return err
		}
		if written > maxBinaryBytes {
			f.Close()
			os.Remove(out)
			return fmt.Errorf("%s in the release is larger than %d MB", member, maxBinaryBytes>>20)
		}
		if err := f.Close(); err != nil {
			os.Remove(out)
			return err
		}
		return nil
	}
	return fmt.Errorf("the download has no %s", member)
}

// isExecutable: [path] is a file (or a link to one) that can be run.
func isExecutable(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir() && fi.Mode()&0111 != 0
}

// handleInstall: GET /api/codex/cli/job | /uninstall-info; POST /api/codex/cli/{install|update|uninstall}.
func (m *Manager) handleInstall(w http.ResponseWriter, r *http.Request, action string) {
	if r.Method == http.MethodGet && action == "uninstall-info" {
		info, _, _ := m.uninstallTargets()
		writeJSON(w, http.StatusOK, info)
		return
	}
	if r.Method == http.MethodGet {
		m.jobMu.Lock()
		job := m.job
		m.jobMu.Unlock()
		var snap interface{}
		if job != nil {
			snap = job.snapshot()
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "job": snap})
		return
	}
	if r.Method != http.MethodPost || (action != "install" && action != "update" && action != "uninstall") {
		writeJSON(w, http.StatusNotFound, map[string]interface{}{"success": false, "error": "unknown cli action"})
		return
	}
	var uninstallReq cliutil.UninstallRequest
	if action == "uninstall" {
		var err error
		uninstallReq, err = cliutil.DecodeUninstallRequest(r)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]interface{}{"success": false, "error": `expected {"delete_data"?}`})
			return
		}
		info, _, _ := m.uninstallTargets()
		if !info.Installed {
			writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "error": "Codex is not installed"})
			return
		}
		if !info.CanUninstall {
			writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "error": info.Reason})
			return
		}
	}
	nj := &installJob{Kind: action, Running: true, Started: time.Now()}
	m.jobMu.Lock()
	if m.job != nil {
		m.job.mu.Lock()
		running := m.job.Running
		m.job.mu.Unlock()
		if running {
			m.jobMu.Unlock()
			writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "error": "an install, update or uninstall is already running"})
			return
		}
	}
	m.job = nj
	m.jobMu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		code := 0
		var err error
		if action == "uninstall" {
			err = m.uninstall(ctx, nj, uninstallReq.DeleteData)
		} else {
			err = m.install(ctx, nj, action == "update")
		}
		if err != nil {
			nj.logf("Error: %v", err)
			code = 1
		}
		nj.mu.Lock()
		nj.Running = false
		nj.ExitCode = &code
		nj.mu.Unlock()
	}()
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "job": nj.snapshot()})
}

func (m *Manager) termuxPackageInstalled() bool {
	if !m.termuxNative() {
		return false
	}
	prefix := m.termuxPrefix()
	dpkgQuery := filepath.Join(prefix, "bin", "dpkg-query")
	if _, err := os.Stat(dpkgQuery); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := m.command(ctx, dpkgQuery, "-W", "-f=${Status}", "codex").Output()
	return err == nil && strings.Contains(string(out), "install ok installed")
}

func (m *Manager) uninstallTargets() (info cliutil.UninstallInfo, binPaths []string, dataPaths []string) {
	prefix := m.termuxPrefix()
	codexHome := m.codexHome()
	packagesDir := filepath.Join(codexHome, "packages")
	localDir := filepath.Join(m.HomeDir, ".local", "bin")
	localBin := filepath.Join(localDir, "codex")
	localHost := filepath.Join(localDir, codeModeHostName)

	dataBytes := int64(0)
	if cliutil.ValidateRemovePath(m.HomeDir, prefix, codexHome) == nil && cliutil.Exists(codexHome) {
		dataBytes = cliutil.PathSizeExcluding(codexHome, packagesDir)
		if dataBytes > 0 || !cliutil.Exists(packagesDir) {
			dataPaths = []string{codexHome}
		}
	}

	info = cliutil.UninstallInfo{
		Success:   true,
		Method:    "files",
		DataBytes: dataBytes,
		DataPaths: cliutil.DisplayPaths(m.HomeDir, prefix, dataPaths),
	}

	bin, err := m.ResolveBinary()
	if err != nil {
		if m.termuxPackageInstalled() {
			bin = filepath.Join(prefix, "bin", "codex")
		} else if cliutil.Exists(packagesDir) {
			info.Installed = true
			info.CanUninstall = true
			binPaths = []string{packagesDir}
			info.BinaryBytes = cliutil.TotalSize(binPaths)
			info.BinaryPaths = cliutil.DisplayPaths(m.HomeDir, prefix, binPaths)
			return info, binPaths, dataPaths
		} else {
			info.Installed = false
			info.CanUninstall = false
			info.Reason = "Codex is not installed."
			return info, nil, dataPaths
		}
	}

	info.Installed = true
	termuxCodexBin := ""
	if prefix != "" {
		termuxCodexBin = filepath.Join(prefix, "bin", "codex")
	}
	if m.termuxNative() && (termuxCodexBin != "" && cliutil.SamePath(bin, termuxCodexBin)) && m.termuxPackageInstalled() {
		info.CanUninstall = true
		info.Method = "termux_pkg"
		rawBins := cliutil.DedupExisting([]string{
			filepath.Join(prefix, "bin", "codex"),
			filepath.Join(prefix, "bin", codeModeHostName),
			filepath.Join(prefix, "share", "doc", "codex"),
		})
		binPaths = rawBins
		info.BinaryBytes = cliutil.TotalSize(binPaths)
		info.BinaryPaths = cliutil.DisplayPaths(m.HomeDir, prefix, binPaths)
		return info, binPaths, dataPaths
	}

	real, rerr := filepath.EvalSymlinks(bin)
	if rerr != nil {
		real = bin
	}
	managed := cliutil.IsUnder(real, packagesDir) ||
		cliutil.IsUnder(bin, packagesDir) ||
		(cliutil.SamePath(bin, localBin) && m.HomeDir != "" && cliutil.IsUnder(real, m.HomeDir))

	if !managed {
		info.CanUninstall = false
		info.Reason = fmt.Sprintf("Codex is installed externally at %s; remove it using the tool that installed it.", bin)
		return info, nil, dataPaths
	}

	var rawBins []string
	if cliutil.Exists(packagesDir) {
		rawBins = append(rawBins, packagesDir)
	}
	rawBins = append(rawBins, bin)
	if cliutil.Exists(localBin) {
		rawBins = append(rawBins, localBin)
	}
	if cliutil.Exists(localBin + ".before-installer") {
		rawBins = append(rawBins, localBin+".before-installer")
	}
	if cliutil.Exists(localHost) {
		rawBins = append(rawBins, localHost)
	}

	binPaths = cliutil.DedupExisting(rawBins)
	info.CanUninstall = true
	info.BinaryBytes = cliutil.TotalSize(binPaths)
	info.BinaryPaths = cliutil.DisplayPaths(m.HomeDir, prefix, binPaths)
	return info, binPaths, dataPaths
}

func (m *Manager) uninstallTermuxPackage(ctx context.Context, j *installJob) error {
	bin := filepath.Join(m.termuxPrefix(), "bin", "pkg")
	if _, err := os.Stat(bin); err != nil {
		bin = filepath.Join(m.termuxPrefix(), "bin", "apt-get")
		return m.runLogged(ctx, j, bin, "remove", "-y", "codex")
	}
	return m.runLogged(ctx, j, bin, "uninstall", "-y", "codex")
}

func (m *Manager) uninstall(ctx context.Context, j *installJob, deleteData bool) error {
	info, binPaths, _ := m.uninstallTargets()
	if !info.Installed {
		return errors.New("Codex is not installed")
	}
	if !info.CanUninstall {
		return errors.New(info.Reason)
	}
	prefix := m.termuxPrefix()
	codexHome := m.codexHome()

	j.logf("Stopping Codex app-server…")
	m.Stop()

	var freed int64
	if info.Method == "termux_pkg" {
		freed += info.BinaryBytes
		if err := m.uninstallTermuxPackage(ctx, j); err != nil {
			return err
		}
		// Clean up any stray ~/.codex/packages left from another install (without following symlinks).
		packagesDir := filepath.Join(codexHome, "packages")
		if cliutil.Exists(packagesDir) && cliutil.ValidateRemovePath(m.HomeDir, prefix, packagesDir) == nil {
			freed += cliutil.PathSize(packagesDir)
			_ = cliutil.SafeRemoveAll(m.HomeDir, prefix, packagesDir)
		}
	} else {
		for _, p := range binPaths {
			sz := cliutil.PathSize(p)
			if err := cliutil.SafeRemoveAll(m.HomeDir, prefix, p); err != nil {
				return fmt.Errorf("could not remove %s: %w", cliutil.DisplayPath(m.HomeDir, prefix, p), err)
			}
			freed += sz
			j.logf("Removed %s (%s)", cliutil.DisplayPath(m.HomeDir, prefix, p), cliutil.FormatBytes(sz))
		}
	}

	m.verMu.Lock()
	m.verBin, m.verModTime, m.version = "", time.Time{}, ""
	m.verMu.Unlock()
	m.mu.Lock()
	m.startErr = nil
	m.mu.Unlock()
	m.provMu.Lock()
	m.provCache = nil
	m.catalogFresh = map[string]bool{}
	m.threadProv = map[string]string{}
	m.provMu.Unlock()

	if deleteData {
		if cliutil.Exists(codexHome) {
			sz := cliutil.PathSize(codexHome)
			if err := cliutil.SafeRemoveAll(m.HomeDir, prefix, codexHome); err != nil {
				return fmt.Errorf("could not remove %s: %w", cliutil.DisplayPath(m.HomeDir, prefix, codexHome), err)
			}
			freed += sz
			j.logf("Removed %s (%s)", cliutil.DisplayPath(m.HomeDir, prefix, codexHome), cliutil.FormatBytes(sz))
		}
		j.logf("Uninstalled Codex and deleted its data (~%s freed).", cliutil.FormatBytes(freed))
	} else {
		j.logf("Uninstalled Codex (~%s freed). Your chats, settings, and login in %s were kept.",
			cliutil.FormatBytes(freed), cliutil.DisplayPath(m.HomeDir, prefix, codexHome))
	}
	m.broadcastState("exited", "")
	return nil
}
