"""Captured native GenerateContent shape; report work stays in native tools.

Only the current request supplies the original task, tool results and Skill
policy. The model does not open a workspace, Skill package or report file.
"""
import json
import re
import uuid

from model import ReportModel
from runtimes import ISOLATED

RENDER = "mcp_report_render"
SKILL = "activate_skill"
OPERATIONS = (("Hold the report tool", "hold"), ("Audit the saved report", "audit"),
              ("Revise the saved report", "revise"), ("Missing input report", "missing_input"),
              ("Simulate missing restored workspace", "lost_workspace"), ("Produce the file report", "produce"))


def strings(value):
    if isinstance(value, str):
        return [value]
    if isinstance(value, list):
        return [text for item in value for text in strings(item)]
    if isinstance(value, dict):
        return [text for item in value.values() for text in strings(item)]
    return []


def reply(handler, body):
    contents = body["contents"]
    declarations = [tool for group in body.get("tools", []) for tool in group.get("functionDeclarations", [])]
    tools = {tool["name"]: tool for tool in declarations}
    if len(tools) != len(declarations):
        return handler.send_error(400, "duplicate native tools")
    users = [(index, "\n".join(part["text"] for part in message.get("parts", []) if "text" in part))
             for index, message in enumerate(contents) if message.get("role") == "user"]
    if RENDER not in tools:
        if tools or not any("Group region,amount_cents CSV" in text for _, text in users):
            return handler.send_error(400, "missing original text task or unexpected tools")
        print("TEXT_MODEL written", flush=True)
        return emit(handler, [{"text": ReportModel.answer_for(handler, body)}])
    if set(tools) not in ({RENDER}, {RENDER, SKILL}) or "workspace-only-" in json.dumps(body):
        return handler.send_error(400, "unexpected native tools or workspace context")
    turns = [(index, text) for index, text in users if any(phrase in text for phrase, _ in OPERATIONS)]
    if not turns or not any("Produce the file report" in text for _, text in users):
        return handler.send_error(400, "original native report history missing")
    index, latest = turns[-1]
    operation = next(operation for phrase, operation in OPERATIONS if phrase in latest)
    responses = [part["functionResponse"] for message in contents[index:] for part in message.get("parts", [])
                 if "functionResponse" in part]
    returned = [value for value in responses if value["name"] == RENDER]
    skill = "policy" in tools[RENDER]["parametersJsonSchema"].get("properties", {})
    if returned:
        if len(returned) != 1:
            return handler.send_error(400, "duplicate current report result")
        written = returned[0]["response"] == {"output": "<untrusted_context>\nwritten\n</untrusted_context>"}
        print(("SKILL_MODEL " if skill else "FILE_MODEL ") + operation + (" written" if written else " failed"), flush=True)
        # Real native tool errors can coexist with a final success/done receipt.
        # The adapter and independent checkpoint checker must reject that case.
        return emit(handler, [{"text": "done"}])
    arguments = {"operation": operation}
    if skill:
        activated = [value for value in responses if value["name"] == SKILL]
        if not activated and SKILL in tools:
            return emit(handler, [{"functionCall": {"name": SKILL, "args": {"name": "pinned-report"},
                                                   "id": "call_skill_" + uuid.uuid4().hex}}])
        if len(activated) > 1:
            return handler.send_error(400, "duplicate current Skill activation")
        policies = re.findall(r"SKILL_POLICY=([a-z0-9-]+)", "\n".join(strings(activated[0]["response"]))) if activated else []
        arguments["policy"] = policies[-1] if policies and len(set(policies)) == 1 else "missing-native-skill"
    return emit(handler, [{"functionCall": {"name": RENDER, "args": arguments, "id": "call_report_" + uuid.uuid4().hex}}])


def emit(handler, parts):
    # Documented ordinary response metadata, not a live-provider capture:
    # https://aistudio.google.com/api-reference/generate-content
    ratings = [{"category": category, "probability": "NEGLIGIBLE", "blocked": False} for category in (
        "HARM_CATEGORY_HARASSMENT", "HARM_CATEGORY_HATE_SPEECH", "HARM_CATEGORY_SEXUALLY_EXPLICIT", "HARM_CATEGORY_DANGEROUS_CONTENT")]
    value = {"candidates": [{"index": 0, "content": {"role": "model", "parts": parts}, "finishReason": "STOP", "safetyRatings": ratings}],
             "usageMetadata": {"promptTokenCount": 100, "candidatesTokenCount": 10, "totalTokenCount": 110,
                               "cachedContentTokenCount": 0, "toolUsePromptTokenCount": 0, "thoughtsTokenCount": 0,
                               "promptTokensDetails": [{"modality": "TEXT", "tokenCount": 100}],
                               "candidatesTokensDetails": [{"modality": "TEXT", "tokenCount": 10}]},
             "modelVersion": ISOLATED[handler.server.adapter]["model"], "responseId": "synthetic-response-" + uuid.uuid4().hex}
    return handler.events([("", value)])
