"""One headless OpenHands turn, for the bridge.

The `openhands` CLI is a terminal UI: it has no headless one-shot mode, so the bridge drives the OpenHands SDK
(`openhands.sdk`, shipped with `openhands-ai`) itself. Every event of the turn becomes one JSON object per line on
stdout, which is the shape the app renders:

  {"type":"action","action":"terminal","args":{"command":"ls"},"message":"ls"}
  {"type":"observation","observation":"terminal","content":"a.txt","extras":{"exit_code":0}}
  {"type":"message","role":"assistant","message":"Done."}

Anything that goes wrong is printed to stderr and ends the process with a non-zero status, so the app shows it as a
failed turn instead of an empty answer.
"""

import argparse
import json
import os
import sys
import traceback


def emit(obj):
    sys.stdout.write(json.dumps(obj, ensure_ascii=False, default=str) + "\n")
    sys.stdout.flush()


def block_text(blocks):
    if not isinstance(blocks, list):
        return "" if blocks is None else str(blocks)
    parts = []
    for block in blocks:
        if isinstance(block, dict):
            text = block.get("text") or block.get("thinking")
        else:
            text = getattr(block, "text", None) or getattr(block, "thinking", None)
        if text:
            parts.append(str(text))
    return "\n".join(parts)


def dump(obj):
    try:
        return obj.model_dump()
    except Exception:
        return {}


class Turn:
    def __init__(self):
        self.actions = {}

    def __call__(self, event):
        kind = type(event).__name__
        if kind == "MessageEvent":
            if getattr(event, "source", "") != "agent":
                return
            text = block_text(getattr(getattr(event, "llm_message", None), "content", []))
            if text.strip():
                emit({"type": "message", "role": "assistant", "message": text})
        elif kind == "ActionEvent":
            data = dump(getattr(event, "action", None))
            thought = block_text(getattr(event, "thought", []))
            if thought:
                data["thought"] = thought
            detail = data.get("command") or data.get("path") or data.get("url") or ""
            name = getattr(event, "tool_name", "") or kind
            self.actions[getattr(event, "tool_call_id", "")] = name
            emit({"type": "action", "action": name, "args": data, "message": detail})
        elif kind == "ObservationEvent":
            data = dump(getattr(event, "observation", None))
            content = block_text(data.get("content"))
            if not content and data.get("content"):
                content = str(data["content"])
            extras = {}
            if "exit_code" in data:
                extras["exit_code"] = data["exit_code"]
            name = getattr(event, "tool_name", "") or self.actions.get(getattr(event, "action_id", ""), "")
            emit({"type": "observation", "observation": name, "content": content, "extras": extras})
            # the finish tool carries the answer: it is the reply, not just the last card's output
            if name == "finish" and content.strip():
                emit({"type": "message", "role": "assistant", "message": content})
        elif kind == "AgentErrorEvent":
            message = getattr(event, "error", "") or "the agent stopped on an error"
            print("Error: " + str(message), file=sys.stderr, flush=True)


def main():
    parser = argparse.ArgumentParser(description="Run one OpenHands turn and print its events as JSON lines.")
    parser.add_argument("-t", "--task", required=True, help="the task, as the user wrote it")
    parser.add_argument("--cwd", default=os.getcwd(), help="the folder the agent works in")
    args = parser.parse_args()

    model = os.environ.get("LLM_MODEL", "").strip()
    api_key = os.environ.get("LLM_API_KEY", "").strip()
    base_url = os.environ.get("LLM_BASE_URL", "").strip()
    if not model:
        print("Error: no model is set for OpenHands (Settings → OpenHands: model and API key)", file=sys.stderr, flush=True)
        return 2
    if not os.path.isdir(args.cwd):
        print("Error: the working folder does not exist: " + args.cwd, file=sys.stderr, flush=True)
        return 2

    try:
        from openhands.sdk import LLM, Agent, Conversation
        from openhands.tools.preset.default import get_default_tools
    except Exception:
        traceback.print_exc()
        print(
            "Error: the OpenHands SDK is not importable here; install the CLI with "
            "`pip install --user --upgrade openhands`",
            file=sys.stderr,
            flush=True,
        )
        return 2

    # stderr is the app's log card: the SDK's INFO logging and litellm's warnings would read as part of the answer
    import logging
    import warnings

    warnings.filterwarnings("ignore", category=UserWarning)

    logging.getLogger("openhands").setLevel(logging.WARNING)

    turn = Turn()
    llm = LLM(model=model, api_key=api_key or None, base_url=base_url or None)
    agent = Agent(llm=llm, tools=get_default_tools())
    # no visualizer: it would print the turn to stdout, where only our JSON lines may go
    conversation = Conversation(agent=agent, workspace=args.cwd, callbacks=[turn], visualizer=None)
    try:
        conversation.send_message(args.task)
        conversation.run()
    finally:
        try:
            conversation.close()
        except Exception:
            pass
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except SystemExit:
        raise
    except Exception:
        traceback.print_exc()
        sys.exit(1)
