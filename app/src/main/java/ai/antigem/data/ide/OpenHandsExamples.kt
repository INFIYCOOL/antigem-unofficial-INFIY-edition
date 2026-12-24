package ai.antigem.data.ide

/**
 * OpenHands (pip package `openhands`) in the guest terminal. The `openhands` command is a terminal UI, so the app's
 * own turns do not go through it: the bridge runs the OpenHands SDK with the driver it writes on the first turn
 * (`~/.antigem/openhands/driver.py`), and that is the one headless run here.
 */
internal val openHandsExamples = listOf(
    QuickCommand("openhands-install", "openhands install",
        "uv tool install openhands 2>/dev/null || pipx install openhands 2>/dev/null || python3 -m pip install --user --upgrade openhands",
        category = "openhands", description = "uv, else pipx, else pip"),
    QuickCommand("openhands-start", "openhands", "openhands", category = "openhands",
        description = "the terminal UI"),
    QuickCommand("openhands-task", "openhands one task, JSON per line",
        "python3 ~/.antigem/openhands/driver.py -t @[\$OPENHANDS_TASK]", category = "openhands",
        description = "the app's driver, written by its first turn: LLM_MODEL, LLM_API_KEY and LLM_BASE_URL come from the environment"),
    QuickCommand("openhands-resume", "openhands --resume …",
        "openhands --resume @[\$OPENHANDS_CONVERSATION]", category = "openhands",
        description = "reopen a conversation by id"),
    QuickCommand("openhands-serve", "openhands serve", "openhands serve", category = "openhands",
        description = "the GUI server, in Docker"),
    QuickCommand("openhands-version", "openhands version",
        "python3 -c \"import importlib.metadata as m; print(m.version('openhands'))\"",
        category = "openhands", description = "the CLI has no --version: ask its package"),
    QuickCommand("openhands-help", "openhands --help", "openhands --help", category = "openhands")
)
