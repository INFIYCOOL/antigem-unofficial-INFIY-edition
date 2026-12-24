# OpenHands in AntiGem

OpenHands (`openhands-ai`, the CLI from All Hands AI) runs on the machine the bridge runs on. This page says what is
in place, and what a chat tab for it would still need.

## What runs

The bridge owns the CLI: it installs it, remembers the model it should use, and runs its headless mode.

```
GET  /api/openhands/status            installed, version, python, installer, running turn, settings
GET  /api/openhands/config            model, base URL, whether a key is set
POST /api/openhands/config            {"model","base_url","api_key","extra_env"}
POST /api/openhands/install           uv tool install openhands-ai, else pipx, else pip --user (in the background)
GET  /api/openhands/job               the install's log so far
POST /api/openhands/run               {"prompt","cwd"} → {"run_id"}
POST /api/openhands/stop              ends the turn and everything it started
GET  /api/openhands/sessions          the turns kept on disk, newest first
GET  /api/openhands/log?id=ID         every line a turn printed
GET  /api/openhands/events            WebSocket: each line as it prints, plus bridge_state frames
```

A turn is:

```
openhands --headless --json --override-with-envs --exit-without-confirmation -t "<the message>"
```

with `LLM_MODEL`, `LLM_API_KEY` and `LLM_BASE_URL` in its environment (that is what `--override-with-envs` reads), the
working folder set to the project, and its own process group so stopping it stops every command it started. Headless
always approves every action — the CLI documents that it cannot be changed — so the working folder is the project the
user opened and never the phone at large.

Every printed line is kept: a JSON object (an action, an observation, a message) is sent as a `line` event with its own
`type` and `action` lifted out; anything else (a warning, a traceback) is sent as a `text` event. The log on disk keeps
both, so a chat can be rebuilt after a restart.

Settings live in `~/.antigem/openhands/config.json`, written `0600`: the key is never sent back to the app, only whether
one is set.

## In the app today

The guest IDE has an **OpenHands** menu (quick commands): install, an interactive run, a headless task, the same run the
bridge makes with your model variables, resume of the last conversation, MCP servers, the web mode, `--version` and
`--help`.

## What a chat tab still needs

`AgentKind` has no `OPENHANDS` yet, and that is the work:

1. `AgentKind.OPENHANDS`, then every exhaustive `when` over it (~90 arms in ~50 files: chat, Jarvis, teams, web sync,
   backups, troubleshoot, home screen). Each arm needs a real answer, not a copy of another harness.
2. `data/agent/openhands/`: a bridge client for the routes above, a chat backend mapping `line`/`text`/`bridge_state`
   events to messages and tool cards, and preferences.
3. A chat screen state (installed, outdated, offline) and a settings page reusing `/install`, `/job` and `/config`.

The bridge side of that is already built and tested; nothing above changes its API.
