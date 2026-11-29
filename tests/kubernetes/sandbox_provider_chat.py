"""Native Chat Completions fixture. All business work happens in native tools.

The model reads only its request, including native read results. It cannot read
the Skill package, report input or workspace on the fixture server filesystem.
"""
import json
import re
import uuid

from model import ReportModel
from runtimes import ISOLATED


def content(value):
    if isinstance(value, str):
        return value
    if isinstance(value, list):
        return "\n".join(content(item) for item in value)
    return value.get("text", "") if isinstance(value, dict) else ""


def reply(handler, body):
    runtime = ISOLATED[handler.server.adapter]
    render_name, skill_name = runtime["render"], runtime["skill"]
    messages = body["messages"]
    users = [content(message.get("content", "")) for message in messages if message.get("role") == "user"]
    latest = users[-1] if users else ""
    functions = {tool["function"]["name"]: tool["function"] for tool in body.get("tools", []) if tool.get("type") == "function"}
    render = functions.get(render_name)
    if render is None:
        if not any("Group region,amount_cents CSV" in text for text in users):
            return handler.send_error(400, "missing native report tool")
        answer = ReportModel.answer_for(handler, body)
        print("TEXT_MODEL written", flush=True)
        return emit(handler, body["model"], text=answer)
    if "workspace-only-" in json.dumps(body):
        return handler.send_error(400, "workspace marker leaked to model")
    if not any("Produce the file report" in text for text in users):
        return handler.send_error(400, "original native history missing")
    operation = next((op for match, op in (
        ("Hold the report tool", "hold"), ("Audit the saved report", "audit"),
        ("Revise the saved report", "revise"), ("Missing input report", "missing_input"),
        ("Simulate missing restored workspace", "lost_workspace")) if match in latest), "produce")
    skill = "policy" in render.get("parameters", {}).get("properties", {})
    call = "call_" + ("skill_" if skill else "file_") + operation + "_" + str(len(users))
    returned = [m for m in messages if m.get("role") == "tool" and m.get("tool_call_id") == call]
    if returned:
        confirmed = "written" in content(returned[-1].get("content", ""))
        print(("SKILL_MODEL " if skill else "FILE_MODEL ") + operation + (" written" if confirmed else " failed"), flush=True)
        return emit(handler, body["model"], text="done")
    args = {"operation": operation}
    if skill:
        read_id = "call_read_skill_" + str(len(users))
        read_results = [content(m.get("content", "")) for m in messages if m.get("role") == "tool" and m.get("tool_call_id") == read_id]
        if not read_results:
            # Pi advertises native Skill locations; a real read call must load
            # the manifest before the model can select its random policy.
            if skill_name == "skill" and skill_name in functions:
                return emit(handler, body["model"], call_id=read_id, name=skill_name, arguments={"name": "pinned-report"})
            locations = re.findall(r"(?:\(|<location>)(/[^\s<()]+/pinned-report/SKILL\.md)(?:\)|</location>)", json.dumps(body, ensure_ascii=False))
            if locations and skill_name == "read" and skill_name in functions:
                return emit(handler, body["model"], call_id=read_id, name=skill_name, arguments={"path": locations[-1]})
            args["policy"] = "missing-native-skill"
        else:
            policies = re.findall(r"SKILL_POLICY=([a-z0-9-]+)", read_results[-1])
            args["policy"] = policies[-1] if policies else "missing-native-skill"
    return emit(handler, body["model"], call_id=call, name=render_name, arguments=args)


def emit(handler, model, text=None, call_id=None, name=None, arguments=None):
    common = {"id": "chatcmpl_" + uuid.uuid4().hex, "object": "chat.completion.chunk", "created": 1, "model": model}
    delta = {"role": "assistant"}
    if call_id:
        delta["tool_calls"] = [{"index": 0, "id": call_id, "type": "function", "function": {"name": name, "arguments": json.dumps(arguments)}}]
    else:
        delta["content"] = text
    chunks = [
        {**common, "choices": [{"index": 0, "delta": delta, "finish_reason": None}]},
        {**common, "choices": [{"index": 0, "delta": {}, "finish_reason": "tool_calls" if call_id else "stop"}]},
        {**common, "choices": [], "usage": {"prompt_tokens": 10, "completion_tokens": 3, "total_tokens": 13}},
    ]
    return handler.events([("", chunk) for chunk in chunks], done=True)
