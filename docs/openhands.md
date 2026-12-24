# OpenHands in AntiGem

OpenHands (`openhands`, the CLI from All Hands AI) runs on the machine the bridge runs on. This page says what is
in place, and what a chat tab for it would still need.

## What runs

The bridge owns the install: it puts the CLI on the machine (`openhands`, from PyPI), remembers the model it should
use, and runs turns itself.

The `openhands` command is a terminal UI and has no headless one-shot mode, so a turn does not go through it: the bridge
writes `~/.antigem/openhands/driver.py` (embedded in the binary) and runs it with the Python the CLI was installed
into, found from the CLI's own shebang. The driver drives the OpenHands SDK that ships with `openhands-ai` — `LLM`,
`Agent` with the default tools, `Conversation` — and prints one JSON object per line for the app.

```
GET  /api/openhands/status            installed, version, python, installer, running turn, settings
GET  /api/openhands/config            model, base URL, whether a key is set
POST /api/openhands/config            {"model","base_url","api_key","extra_env"}
POST /api/openhands/install           uv tool install openhands, else pipx, else pip --user (in the background)
GET  /api/openhands/job               the install's log so far
POST /api/openhands/run               {"prompt","cwd"} → {"run_id"}
POST /api/openhands/stop              ends the turn and everything it started
GET  /api/openhands/sessions          the turns kept on disk, newest first
GET  /api/openhands/log?id=ID         every line a turn printed
GET  /api/openhands/events            WebSocket: each line as it prints, plus bridge_state frames
```

A turn is:

```
<python the CLI uses> ~/.antigem/openhands/driver.py -t "<the message>" --cwd "<the chat's folder>"
```

with `LLM_MODEL`, `LLM_API_KEY` and `LLM_BASE_URL` in its environment, the working folder set to the project, and its
own process group so stopping it stops every command it started. A run approves every action (nobody is in front of the
phone to confirm them), so the working folder is the project the user opened and never the phone at large.

Every printed line is kept: a JSON object (an action, an observation, a message) is sent as a `line` event with its own
`type` and `action` lifted out; anything else (a warning, a traceback) is sent as a `text` event. The log on disk keeps
both, so a chat can be rebuilt after a restart.

Settings live in `~/.antigem/openhands/config.json`, written `0600`: the key is never sent back to the app, only whether
one is set.

## In the app

OpenHands is a full agent kind (`AgentKind.OPENHANDS`), next to Antigravity, Claude Code, OpenCode, Codex, DeepSeek
Harness and the on-device models:

- **Chat.** `data/agent/openhands/` holds the bridge client (`OpenHandsBridgeClient`: events WebSocket, status, config,
  install, job, stop), the chat store (`OpenHandsChatStore`, one JSON file per chat under `files/agent/openhands/chats`),
  the preferences (`OpenHandsPreferences`: the last chat) and the backend (`OpenHandsChatBackend`). A turn maps the
  bridge's events to chat messages: a `message`/`action`/`observation` line becomes text or a tool card, a `text` line a
  warning block, and `bridge_state` frames settle the turn (finished, stopped, dropped). One turn runs at a time.
- **Settings → OpenHands** (`ui/openhands/OpenHandsSettingsScreen.kt`): the state of the install (version, installer),
  Install/Update with the log while it runs, and the model, base URL and API key a turn uses. The key is written on the
  server (`0600`) and only "a key is set" comes back.
- **Everything else answers for it**: the agent picker and its logo/colour, the sidebar (rename, archive, delete),
  home-screen shortcuts, Troubleshoot, Web Sync labels, the settings search, and the memory pages (OpenHands keeps its
  own conversation, the app keeps none).

Three things are deliberately unlike the other CLI agents:

- **One turn at a time, from the chat.** Headless always approves every action and cannot be told otherwise, so a turn
  is started only by the chat on screen (`sendMessage`), stopped there, and never by a team member (Teams rejects it) or
  a Jarvis task (it says to open the chat). That keeps a background task from running commands in a folder nobody is
  watching.
- **No app-side skills or MCP.** OpenHands loads skills and MCP servers from its own config; the app does not write into
  it, and Settings → Editions skips it.
- **No reasoning effort and no slash commands**: the CLI has neither, so the app hides both for it.

The bridge side of that is unchanged and still covered by its tests.
