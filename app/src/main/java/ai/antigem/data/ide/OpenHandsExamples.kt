package ai.antigem.data.ide

/**
 * OpenHands (pip package `openhands-ai`) in the guest terminal. Its headless run is the one the bridge drives for the
 * app (`/api/openhands/`: same flags, same model variables), so these commands are also the way to use it by hand.
 */
internal val openHandsExamples = listOf(
    QuickCommand("openhands-install", "openhands install",
        "uv tool install openhands-ai 2>/dev/null || pipx install openhands-ai 2>/dev/null || python3 -m pip install --user --upgrade openhands-ai",
        category = "openhands", description = "uv, else pipx, else pip"),
    QuickCommand("openhands-start", "openhands", "openhands", category = "openhands"),
    QuickCommand("openhands-task", "openhands --headless -t …", "openhands --headless -t @[\$OPENHANDS_TASK]",
        category = "openhands"),
    QuickCommand("openhands-task-json", "openhands --headless --json -t …",
        "openhands --headless --json -t @[\$OPENHANDS_TASK]", category = "openhands",
        description = "one JSON object per line"),
    QuickCommand("openhands-env", "openhands with a model from variables",
        "LLM_MODEL=@[\$LLM_MODEL] LLM_API_KEY=@[\$LLM_API_KEY] LLM_BASE_URL=@[\$LLM_BASE_URL] openhands --headless --override-with-envs -t @[\$OPENHANDS_TASK]",
        category = "openhands", description = "the flags the bridge uses"),
    QuickCommand("openhands-resume", "openhands --resume", "openhands --resume", category = "openhands"),
    QuickCommand("openhands-last", "openhands --resume --last", "openhands --resume --last", category = "openhands"),
    QuickCommand("openhands-approve", "openhands --always-approve", "openhands --always-approve",
        category = "openhands", description = "headless approves every action anyway"),
    QuickCommand("openhands-mcp", "openhands mcp list", "openhands mcp list", category = "openhands"),
    QuickCommand("openhands-mcp-add", "openhands mcp add antigem --transport http …",
        "openhands mcp add antigem --transport http @[\$ANTIGEM_MCP_URL]", category = "openhands"),
    QuickCommand("openhands-web", "openhands web", "openhands web --port 3000", category = "openhands"),
    QuickCommand("openhands-version", "openhands --version", "openhands --version", category = "openhands"),
    QuickCommand("openhands-help", "openhands --help", "openhands --help", category = "openhands")
)
