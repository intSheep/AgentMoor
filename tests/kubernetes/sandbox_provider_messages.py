"""Fixed Claude Messages fixture; business files stay in the native tool.

The response sequence is the six-event stream consumed by native 2.1.330.
Skill policy comes only from this turn's native slash-command expansion.
"""
import json
import re
import uuid

from model import ReportModel

VERSION = "2023-06-01"
BETAS = frozenset(("claude-code-20250219", "interleaved-thinking-2025-05-14",
                   "context-management-2025-06-27", "thinking-token-count-2026-05-13", "effort-2025-11-24"))
RENDER = "mcp__report__render"
OPERATIONS = (("Hold the report tool", "hold"), ("Audit the saved report", "audit"),
              ("Revise the saved report", "revise"), ("Missing input report", "missing_input"),
              ("Simulate missing restored workspace", "lost_workspace"), ("Produce the file report", "produce"))


def content(value):
    if isinstance(value, str):
        return value
    if isinstance(value, list):
        return "\n".join(content(block) for block in value)
    return value.get("text", "") if isinstance(value, dict) else ""


def reply(handler, body):
    messages = body["messages"]
    tools = {tool["name"]: tool for tool in body.get("tools", [])}
    users = [content(message["content"]) for message in messages if message["role"] == "user"
             and not any(isinstance(block, dict) and block.get("type") == "tool_result"
                         for block in message["content"] if isinstance(message["content"], list))]
    if RENDER not in tools:
        if tools or not any("Group region,amount_cents CSV" in text for text in users):
            return handler.send_error(400, "missing original text task or unexpected tools")
        print("TEXT_MODEL written", flush=True)
        return emit(handler, body["model"], text=ReportModel.answer_for(handler, body))
    if set(tools) != {RENDER} or "workspace-only-" in json.dumps(body):
        return handler.send_error(400, "unexpected native tools or workspace context")
    turns = [text for text in users if any(phrase in text for phrase, _ in OPERATIONS)]
    if not turns or not any("Produce the file report" in text for text in users):
        return handler.send_error(400, "original native report history missing")
    latest = turns[-1]
    operation = next(operation for phrase, operation in OPERATIONS if phrase in latest)
    call = "toolu_report_" + operation + "_" + str(len(turns))
    returned = [block for message in messages if message["role"] == "user"
                and isinstance(message["content"], list) for block in message["content"]
                if block.get("type") == "tool_result" and block.get("tool_use_id") == call]
    skill = "policy" in tools[RENDER]["input_schema"].get("properties", {})
    if returned:
        written = returned[-1].get("is_error") is not True and content(returned[-1].get("content")) == "written"
        print(("SKILL_MODEL " if skill else "FILE_MODEL ") + operation + (" written" if written else " failed"), flush=True)
        # A native success receipt cannot turn a failed real tool into success;
        # the adapter and independent asset checker must reject that case.
        return emit(handler, body["model"], text="done")
    arguments = {"operation": operation}
    if skill:
        policies = re.findall(r"SKILL_POLICY=([a-z0-9-]+)", latest)
        arguments["policy"] = policies[-1] if policies else "missing-native-skill"
    return emit(handler, body["model"], call_id=call, arguments=arguments)


def emit(handler, model, text=None, call_id=None, arguments=None):
    tool = call_id is not None
    message = {"id": "msg_" + uuid.uuid4().hex, "type": "message", "role": "assistant", "model": model,
               "content": [], "stop_reason": None, "stop_sequence": None,
               "usage": {"input_tokens": 100, "output_tokens": 10, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0}}
    block = {"type": "tool_use", "id": call_id, "name": RENDER, "input": {}} if tool else {"type": "text", "text": ""}
    delta = {"type": "input_json_delta", "partial_json": json.dumps(arguments)} if tool else {"type": "text_delta", "text": text}
    frames = [
        ("message_start", {"type": "message_start", "message": message}),
        ("content_block_start", {"type": "content_block_start", "index": 0, "content_block": block}),
        # Standard provider heartbeat, constructed from the documented shape:
        # https://platform.claude.com/docs/en/build-with-claude/streaming
        ("ping", {"type": "ping"}),
        ("content_block_delta", {"type": "content_block_delta", "index": 0, "delta": delta}),
        ("content_block_stop", {"type": "content_block_stop", "index": 0}),
        ("message_delta", {"type": "message_delta", "delta": {"stop_reason": "tool_use" if tool else "end_turn", "stop_sequence": None},
                           "usage": {"output_tokens": 10}}),
        ("message_stop", {"type": "message_stop"}),
    ]
    return handler.events(frames, named=True)
