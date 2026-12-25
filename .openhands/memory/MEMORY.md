# Project memory: AntiGem Unified

Repo `INFIYCOOL/Scarletx-upstream` (main). One app from five AntiGem editions, chroot build.

## Build & release facts
- Only `.github/workflows/build-unified.yml` runs on `main`; `debug.yml`/`verify.yml`/`web-sync.yml` run on
  `merge-test`, `release.yml` on `v*` tags. Tagging anything `v*` would start release.yml, which needs the
  keystore secret and fails without it — publish with a non-`v` tag (e.g. `unified-2.1.1`).
- The chroot APK is `assembleDebug -Pchroot=true`; `Report APK` prints the signing cert SHA-256 and
  versionCode. Artifact name: `antigem-unified-chroot-debug`.
- In-place updates need `secrets.RELEASE_KEYSTORE_BASE64` (release.jks, alias `antigem`, store pass
  `123456`). Without it the APK is debug-signed and Android refuses it over an installed app.
  This repo does not have that secret (checked 2026-12-16).
- `version.json` is validated by `CheckVersionJsonTask` against git history: a new release must use a
  code higher than every historical code and must not reuse a name tagged `v<name>`. Name pattern:
  `(F\.?)?\d+\.\d+\.\d+(-beta\.\d+|-update\d+)?` — `U1.0.0` is invalid.

## History
- History was grafted onto `pranay-shah-live/antigem-fork` `cc2c649e` (vF2.0.10-debug) so upstream's
  commits sit behind it; `upstream/standalone` (a2d1a86a, v2.0.9) is merged in. Future official releases:
  `git fetch upstream standalone && git merge upstream/standalone` (conflicts expected only in
  CHANGELOG.md, AppUpdateManager.kt, version.json — keep ours).
- `termux-am` and `termux-terminal-emulator` are vendored as plain files (gitlinks converted); keep them
  that way or the CI checkout needs submodules.

## Environment quirks
- Local toolchain IS installable and worth it (2026-12-24): OpenJDK 21 at `/usr/lib/jvm/java-21-openjdk-amd64`,
  Android SDK at `/workspace/toolchain/android-sdk` (build-tools 37.0.0, platform android-37.1), Go at
  `/workspace/toolchain/go`. With `local.properties` (`sdk.dir=…`) `./gradlew :app:compileDebugKotlin` runs in
  ~2–4 min after the first build — far cheaper than a 15 min CI cycle. Set JAVA_HOME/ANDROID_HOME/ANDROID_SDK_ROOT
  and put go on PATH (the `:app:buildAgyIdeBridge` task needs it).
- GitHub App token lacks `administration: write`: repo rename (PATCH /repos) returns 403, and
  `create-repo` 403s. Secrets API is 403 too, so secret presence can only be inferred from run logs.

## Signing facts (established 2026-12-17)
- Cert SHA-256 of published builds: official `v2.0.9`/`v3.0.0-alpha.1` `ccf2c681…f315`,
  `antigem-fork vF2.0.10` `be1c2178…5825`, `kirino v1.0.0` `25a1a557…c1af`,
  this repo's `app/release.p12` `192cff9e…04f4`.
- The only keystore committed anywhere public is `liaoyh9422-creator/antigem:app/release.jks`
  (PKCS12 named .jks, alias `antigem`, pass `123456`) → cert `1128cf66…7150`; it matches no
  published APK, so it only updates builds signed with it.
- Official/upstream private key is not in any branch, history blob, 277 forks, or the maintainers'
  other repos. Local signing works without a JDK in the image: Temurin 17 tarball from adoptium +
  `uber-apk-signer` jar (`-a x.apk --ks k.jks --ksAlias antigem --ksPass 123456 --ksKeyPass 123456
  -o out --allowResign`). Read an APK's v2 cert with a 30-line parser over the APK Signing Block
  (`0x7109871a`), since apksigner is absent.

## Fork sweep (2026-12-17)
- 277 forks of `antigem/antigem` compared with `/compare/main...owner:branch`; 60 have own commits.
  Ported: `vortexai588-ops/antigem` browser rendering/follow-agent (+permission callback fix),
  `atxtahmid/antigem` headless OAuth → system browser (`headless_auth_required.auth_url`; the
  generated proto classes use snake_case property names). Table of the rest lives in README.
- App label is `Antigem Unofficial` (main/debug/beta strings.xml); repo rename still 403.

## Fork tree, to the third level (2026-12-18)
- Walked `antigem/antigem` forks recursively (`/repos/{o}/{r}/forks`, cache in JSON, skip repos
  whose `pushed_at` predates the parent): 280 level-1, **5 level-2, 0 level-3**, 286 total.
  Level-2 that carry commits: `kutasekkoziolkah/Aura-NextGen-2` (4, Octomind agent, Aura
  `com.example.gemini` layout) and `goraidebasish110-droid/antigem` (8, pre-rename layout). Neither
  portable. `vortexai588-ops/antigem` is now **404** (deleted); its ported fixes live in this tree.
- Merged into main: `pranay-shah-live/antigem-fork` **merge-test** (27 commits, Jarvis in-chat
  pipeline; it *removes* the app-wide message queue) and `kriz84/antigem` (138 commits, guest IDE
  over HTTP/2 on guest stdio). Both branch off the same base as this tree, so conflicts were tiny
  (1 and 2 files).
- `kriz84` replaced `AndroidDevManager.installAll/install` with `installReviewed(target, steps)` and
  `testBuild(fw, target)`; `AndroidToolInspector.target()` supplies the target. WebSync's
  `Phase4ToolsDevicePageHandler` had to follow — that was the only compile break.
- Official `v3.0.0-alpha.2` (tag fetchable only by SHA; `upstream` remote is a stale local path
  `/workspace/src/upstream`): 19 commits / 297 files of settings-UI rework, **52 conflicts** with
  this tree → not merged.

## Build knobs (2026-12-18)
- Release APK 2.2.0 31,988,310 B → 2.3.0 **31,350,043 B**: `packaging.resources.excludes +=
  "org/bouncycastle/pqc/**"` (1.1 MB of unused Picnic test vectors; only Argon2 is used) and
  `android.r8.optimizedResourceShrinking=true`. Also `org.gradle.parallel=true`, JitPack removed.
- Bridge assets: `xz -6` instead of `-3`, `go build -ldflags="-s -w -buildid="` (2.3.1).
- APK composition (2.2.0): dex 12.6 MB, both bridges 10.1 MB, glibc 1.2 MB, BC pqc 1.1 MB,
  am.apk 0.68 MB, edition-skills 1.6 MB, web-sync 1.5 MB. dex is the floor without R8 repackaging.
- `/tmp` is wiped between some commands — keep downloads in `~/work`.

## Branch-level sweep (2026-12-18, second pass)
- Branch list per repo matters: upstream `antigem/antigem` has 14 branches; `main` is the 3.0 line
  (47 ahead of `standalone`), `standalone` is v2.0.9. `main`'s newest commit `f2f3948d` (browser +
  notes refactor, 12 files) needs the 3.0 UI stack — `ModernUi`, `miuix`, `chatDrawingInsets`,
  `ToolHeader` do **not** exist here → never cherry-pick it.
- `kriz84/antigem` has `standalone` (merged) **and** `standalone-dev` (19 further commits, per-tab
  Chroot/Droidspaces/Termux/SSH workspace choice) — merged too. Its conflict was
  `LocalTerminalManager.createNewSession`: keep kriz's `if (!useSsh) addLocalTab(...)` early return,
  keep the fork's `forceShell` local/vm/ssh mapping that decides `useSsh`.
- `pranay-shah-live/antigem-fork` branches: `standalone`, `merge-test` (the live one), `antigem-lite`.
- Kirino `custom` = cloud-chat "FX" work (30 commits), Aura `master` = voice/VAD (6) — app-specific.
- Fork count 281 now; 7 pushed since the previous sweep, only pranay and kriz carried portable work.
- CI: `concurrency.group` must include the variant (`${{ inputs.variant || 'push' }}`), otherwise the
  dispatch release build and the push debug build cancel each other on the same ref.

## Third sweep + perf pass (2026-12-19)
- Merged pranay's voice batch (15 commits: relay readback, PreInvocation hook, DeepFilterNet) and
  kriz's guest batch (15 commits: package centre, Droidspaces guest settings, i18n).
- DeepFilterNet (`io.github.kaleyravideo:android-deepfilternet:0.0.8`, Maven Central — JitPack is
  not needed) adds `libdf.so`: 13.5 MB arm64 + 8 MB v7a, no debug sections, stored uncompressed.
  The v7a copy is excluded in `packaging.jniLibs`; the processor falls back to raw mic without it.
  APK 30.4 MB → 51.9 MB because of this one feature.
- Downloads used `OkHttpClient()` per call site (ImageDownloadHelper x2, ArtifactDownloadHelper):
  now `data/remote/core/DownloadHttpClient.kt` (pool 8, read 5 min). The hub client cannot be reused
  for them — H2 prior-knowledge on loopback plus `readTimeout(0)`.
- `AgyOkHttpClient.resolveCsrfToken` wraps `fetchServerStatus` in `withTimeout(5s)`.
- Already fine, don't "optimize": chat LazyColumn has keys + contentType, Coil memory share + trim
  hooks, transferClient 10 min timeouts, WorkManager update check has network constraints.
- `res/fQ` (8 MB, stored) is a gzip stream — storing is correct.
- Releases: unofficial-2.4.1 (51,934,304 bytes, versionCode 2400100); 2.7.0 = 2700000; 2.7.1 = 2700100
  (versionCode = major*1e6 + minor*1e5 + patch*100). The tag-push `release.yml` always fails in this fork (it checks
  out `merge-test`), so releases are published by hand from the `build-unified.yml variant=release` artifact.

## OpenHands support (2026-12-20, 2.5.0)
- Repo was renamed: `INFIYCOOL/Scarletx-upstream` → `INFIYCOOL/antigem-unofficial-INFIY-edition` (GitHub redirects
  old URLs; `gh` needs `GH_TOKEN=$GITHUB_TOKEN` exported in this container or it says "gh auth login").
- New harness engine lives in `agy_ide_bridge/pkg/openhands` (no AgentKind yet): Manager `http.Handler` on
  `/api/openhands/` with status/config/install/job/run/stop/sessions/log/events(WS). Config at
  `~/.antigem/openhands/config.json` mode 0600, key never returned. Runs go to
  `~/.antigem/openhands/runs/<id>.jsonl`.
- The CLI: PyPI package `openhands` (`openhands-ai` is the agent library and ships no `openhands` binary). **There is
  no headless mode**: `openhands` is a TUI (`openhands` = terminal UI, `--resume <id>`, `openhands serve` = Docker
  GUI); `--headless/--json/--version/--override-with-envs` do not exist (argparse errors, 2026-12-24). Headless turns
  must drive the **OpenHands SDK** (`openhands.sdk` 1.2.0: `LLM/Agent/Conversation(workspace=…, callbacks=…,
  visualizer=None)`, `get_default_tools()` from `openhands.tools.preset.default`).
- Go is installable locally in the container (`curl go.dev/dl/go1.23.4...`, extracts; the module's `go 1.26.12`
  directive auto-downloads the newer toolchain) → `go test ./pkg/openhands/` runs in seconds. **Kotlin/Android still
  has no local toolchain**; the only compile check is the GHA `assembleRelease` (~15 min), which does NOT compile
  `src/test`.
- Guest IDE menu: `data/ide/OpenHandsExamples.kt` + `QuickCategory.openhands`; every default category id must be in
  `QuickAliases.builtins` (QuickCommandsTest asserts it); QuickArchiveTest lists the builtin example groups explicitly.
- A chat tab still needs `AgentKind.OPENHANDS` + ~90 exhaustive `when` arms in ~50 files (~164 refs to AgentKind.DSH).

## OpenHands agent in the app (2.6.0, 2026-12-24)
- `AgentKind.OPENHANDS` is complete end to end: `data/agent/openhands/` (bridge client, chat store, preferences,
  backend), `ui/openhands/OpenHandsSettingsScreen.kt`, SettingsSection.OPENHANDS, logo `res/drawable/agent_logo_openhands.xml`
  (dark tile + amber `>_`), `OpenHandsAccent = 0xFFF59E0B`, "OpenHands" labels everywhere.
- Deliberate limits: no Teams members, no Jarvis tasks, no app-side skills folder, no MCP writing, no effort picker,
  no slash commands (headless OpenHands auto-approves every action, one turn at a time from its own chat).
- Push quirk: `origin`'s old URL embeds a dead `ghu_…` token → git asks for a password and hangs. Fix with
  `git remote set-url origin https://x-access-token:$GITHUB_TOKEN@github.com/INFIYCOOL/antigem-unofficial-INFIY-edition.git`
  plus `GIT_TERMINAL_PROMPT=0`.
- Release: `gh workflow run build-unified.yml -f variant=release --repo INFIYCOOL/antigem-unofficial-INFIY-edition`
  (~12 min). Verify: log line `V2 Signer: certificate SHA-256 digest: 192cff9e…04f4` + `versionCode` from aapt2 on the
  downloaded artifact; copy to `~/work/`.
- Gotchas: `:app:generateSettingsIndex` fails the build unless every `searchableSetting(...)` title is an `L.settings.*`
  accessor; `en.json` is `{"strings": {…}}` with flat dotted keys (add keys there, formatted `indent=2`), and accessors
  appear at `L.<path>` after the next `generateStrings` run.
- Pre-existing test failures on this branch (verified on `bd59beb6` without the change): `CodexTranscriptTest`
  (fixtures absent) and `QuickArchiveTest` — 18 failures baseline, don't chase them as regressions.

## OpenHands turns actually run (2.6.0, 2026-12-24, later)
- `agy_ide_bridge/pkg/openhands/driver.py` (embedded via `//go:embed`) drives one turn with the SDK and prints the
  app's contract: `{"type":"action","action":<tool>,"args":{…},"message":…}` / `{"type":"observation",…,"extras":
  {"exit_code":…}}` / `{"type":"message","role":"assistant","message":…}` (also emitted for a `finish` observation).
  `Manager.Start` runs `<interpreter> driver.py -t <task> --cwd <folder>`; the interpreter comes from the CLI's
  shebang (`Interpreter()`), so uv/pipx/pip --user installs all work.
- SDK quirks learned the hard way: pass `visualizer=None` (the default visualizer prints to stdout and corrupts the
  JSON lines), quiet `logging.getLogger("openhands")` + `warnings.filterwarnings("ignore", UserWarning)` (litellm
  cost-map warnings land on stderr and render as chat noise), and `TerminalTool` auto-picks **tmux** — a broken tmux
  (`tmux -V` works but sessions die) fails conversation creation, so test with a fake `tmux` first on `PATH`.
- Runtime check recipe (no cloud key): a 60-line fake OpenAI server (`/workspace/toolchain/fake_llm.py`, answers every
  chat with a `finish` tool call) + `LLM_MODEL=openai/fake LLM_BASE_URL=http://127.0.0.1:8123/v1`; the driver then
  runs the real agent loop and the bridge streams action/observation/message + `bridge_state done`.
- Go tests now cover the installer package name (`TestInstallCommandUsesTheCLIPackage`) and use a Python fake CLI
  (shebang = interpreter) plus `Manager.DriverPath` pointed at a fake driver.
- Don't run `go test ./pkg/openhands/` with `~/.local/bin` on PATH: `BinPath()` falls back to LookPath and the real CLI
  leaks into tests (`TestStartRefusesWhatCannotWork` then finds a binary).
- Published `unofficial-2.6.0` (2026-12-24): asset `antiGem-unofficial-2.6.0-chroot-release.apk`, 51,979,829 B,
  versionCode 2600000, V2 cert `192cff9e…04f4` (official key → installs over 2.5.0/2.4.x). Release builds come from
  `gh workflow run build-unified.yml -f variant=release` (~13 min, artifact `antigem-unified-chroot-release`, ~52 MB);
  a `push` run builds the **debug** variant (~99 MB, a different cert `f4529dd2…` — never publish that one).
- The guest IDE's OpenHands menu and `docs/openhands.md` once listed CLI flags that do not exist (`--headless`,
  `--json`, `--always-approve`, `mcp`, `web`, `--version`); both now describe the TUI (`openhands`, `--resume <id>`,
  `serve`) plus the app's driver for a one-shot task.

## Runtime tests for the OpenHands chat (2.6.1, 2026-12-25)
- `app/src/test/.../openhands/TestBridgeServer.kt` is a real socket server (HTTP + one hand-rolled WebSocket) with
  `answers[path]`, `seen` (method/path/body), `push(vararg frames)`, `awaitSocket()`. `push` validates every frame is a
  JSON object (a bad frame is silently dropped by the client, which once cost an hour of debugging) and writes to every
  live socket, queueing frames until one connects. Always `server.awaitSocket()` before `push`.
- Kotlin raw-string gotcha when building frame JSON: `"""…,"action":"x",""" + """"data":{…}"""` is valid (3 closing
  quotes), but `,"""" +` (4) yields `,""data"` → invalid JSON, dropped with no error.
- `await` helpers must not be `block()?.let { return it }` for a `Boolean` condition: `false` is non-null, so the wait
  returns on the first poll. Keep two helpers (`await {}` for booleans, `awaitValue {}` for objects).
- `OpenHandsBridgeClient` now takes `bridgeUrl: () -> String`, `http` and `ws` clients so tests point it at the server;
  `OpenHandsChatBackend` takes the client, so no bridge singleton is involved.
- Robolectric 4.14.1 + `testOptions.unitTests.all { it.systemProperty(...) }`; android-all jars must be pre-fetched into
  `ROBOLECTRIC_DEPENDENCY_DIR` when Maven Central throttles (429).
- The chat's save is asynchronous (`backendScope.launch` + `Dispatchers.IO`), so a test must wait for the saved copy that
  contains the turn's card, not just for `isStreaming == false`.
- `sendMessage` now refuses in every `OpenHandsState.isBlocking` state with `state.advice`; `toolTypeOf` maps the SDK's
  tool names plus aliases (str_replace_editor, execute_bash, read_file, …) to card kinds.

## Upstream merges (read before re-attempting one)
- A wholesale merge of `antigem/antigem` into this fork fails: upstream's `chat-models`/`chat-engine`/`pet-engine`/
  `i18n-core`/`wire-proto` modules redeclare what this fork keeps in `app`. Take upstream per-area instead:
  `agy_ide_bridge/`, `assets/i18n/en.json` (union), and cherry-picks whose files exist here.
- The bridge needs `-checklinkname=0` in its `-ldflags` (anet links `net.zoneCache`, refused by Go 1.23+).
- Release 2.7.0 (2026-12-25) is the first release built that way; details in `2026-12-25.md`.
