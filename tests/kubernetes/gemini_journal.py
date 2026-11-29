"""Independent test oracle for the captured Gemini 0.70 JSONL journal.

Derive a view without changing source bytes. Unknown control records fail;
native scheduled/success updates and equivalent content-only patches remain
distinct from another execution of a tool.
"""
import copy


def context(content):
    return (isinstance(content, list) and len(content) == 1 and set(content[0]) == {"text"}
            and isinstance(content[0]["text"], str) and content[0]["text"].startswith("<session_context>\n")
            and content[0]["text"].endswith("</session_context>"))


def parts(message):
    content = message["content"]
    if isinstance(content, list):
        return content
    assert isinstance(content, str)
    value = [{"text": content}] if content else []
    return value + [{"functionCall": {"id": tool["id"], "name": tool["name"], "args": tool["args"]}}
                    for tool in message.get("toolCalls", [])]


def view(rows, session):
    assert rows and rows[0].get("sessionId") == session and rows[0].get("kind") == "main"
    assert isinstance(rows[0].get("projectHash"), str) and rows[0]["projectHash"]
    messages = {}
    for raw in rows[1:]:
        row = copy.deepcopy(raw)
        if "$set" in row:
            assert set(row) == {"$set"} and isinstance(row["$set"], dict) and row["$set"]
            assert set(row["$set"]) <= {"lastUpdated", "sessionId"}
            assert all(isinstance(value, str) and value for value in row["$set"].values())
            assert row["$set"].get("sessionId", session) == session
        elif "$patch" in row:
            assert set(row) == {"$patch"} and isinstance(row["$patch"], dict) and set(row["$patch"]) == {"updates"}
            updates = row["$patch"]["updates"]
            assert isinstance(updates, list) and updates
            changed = set()
            for update in updates:
                assert set(update) == {"id", "content"} and update["id"] in messages and update["id"] not in changed
                previous = messages[update["id"]]
                assert (previous["type"] == "user" and context(previous["content"]) and context(update["content"])) or parts(previous) == update["content"]
                previous["content"] = update["content"]
                changed.add(update["id"])
        else:
            assert not any(key.startswith("$") for key in row), "unknown journal control cannot be ignored"
            assert row.get("type") in ("user", "gemini") and isinstance(row.get("id"), str) and row["id"].strip()
            assert isinstance(row.get("timestamp"), str) and isinstance(row.get("content"), (str, list))
            if isinstance(row["content"], list):
                assert all(isinstance(part, dict) for part in row["content"])
            if row["id"] in messages:
                previous = messages[row["id"]]
                assert previous["type"] == row["type"] == "gemini" and previous["timestamp"] == row["timestamp"]
                assert previous.get("model") == row.get("model") and previous["content"] == row["content"]
                old = {tool["id"]: tool for tool in previous.get("toolCalls", [])}
                new = {tool["id"]: tool for tool in row.get("toolCalls", [])}
                assert set(old) <= set(new)
                for identity, tool in old.items():
                    assert new[identity]["name"] == tool["name"] and new[identity]["args"] == tool["args"]
                    if "error" in tool:
                        assert "error" in new[identity] and new[identity]["error"] == tool["error"], "a tool error cannot disappear"
                    if tool["status"] != "scheduled":
                        assert new[identity] == tool, "a completed tool cannot be rewritten"
            tools = row.get("toolCalls", [])
            assert isinstance(tools, list) and len({tool["id"] for tool in tools}) == len(tools)
            assert all(isinstance(tool.get("id"), str) and tool["id"].strip() and isinstance(tool.get("args"), dict)
                       and tool.get("status") in ("scheduled", "success", "error") for tool in tools)
            messages[row["id"]] = row
    values = list(messages.values())
    identities = [tool["id"] for row in values for tool in row.get("toolCalls", [])]
    assert len(identities) == len(set(identities)), "tool identity reused across native messages"
    return values


def successful_results(messages):
    """Bind every durable response, including history, to exactly one real call."""
    calls, results = {}, {}
    for position, message in enumerate(messages):
        tools = message.get("toolCalls", [])
        assert not tools or message["type"] == "gemini", "only the model can request a tool"
        for tool in tools:
            assert tool["id"] not in calls
            calls[tool["id"]] = (position, tool)
        content = parts(message)
        for part in content:
            kinds = set(part) & {"text", "functionCall", "functionResponse"}
            assert len(kinds) == 1 and set(part) <= kinds | {"thoughtSignature"}, "ambiguous native content part"
        response_parts = [part for part in content if "functionResponse" in part]
        assert not response_parts or (message["type"] == "user" and len(response_parts) == len(content)), "tool responses cannot hide business text"
        for part in content:
            if "functionCall" in part:
                call = part["functionCall"]
                assert message["type"] == "gemini" and any(
                    call == {"id": tool["id"], "name": tool["name"], "args": tool["args"]} for tool in tools
                ), "content contains an unrecorded tool call"
        for part in response_parts:
            response = part["functionResponse"]
            assert isinstance(response, dict) and set(response) == {"id", "name", "response"}
            assert isinstance(response["id"], str) and response["id"].strip() and response["id"] not in results
            assert isinstance(response["response"], dict)
            results[response["id"]] = (position, response)
    assert set(calls) == set(results), "every tool response must have one matching call"
    for identity, (position, tool) in calls.items():
        result_position, response = results[identity]
        assert position < result_position and response["name"] == tool["name"]
        assert tool["status"] == "success" and "error" not in tool, "a failed or unfinished tool is not a successful checkpoint"
        assert "error" not in response["response"], "a failed native response is not a successful checkpoint"
        assert tool["result"] == [{"functionResponse": response}]
        assert not any(message["type"] == "user" and not context(message["content"])
                       and not any("functionResponse" in part for part in parts(message))
                       for message in messages[position + 1:result_position]), "a tool result crossed a business turn"
        assert not any(message["type"] == "gemini" and not message.get("toolCalls")
                       and any(part.get("text", "").strip() for part in parts(message))
                       for message in messages[position + 1:result_position]), "a tool result arrived after the model's final answer"
    return results


def current_turn(rows, session):
    messages = view(rows, session)
    successful_results(messages)
    users = [index for index, row in enumerate(messages) if row["type"] == "user" and not context(row["content"])
             and not any("functionResponse" in part for part in parts(row))]
    assert users, "native result must follow a current business user"
    turn = messages[users[-1]:]
    assert len(turn) > 1 and turn[-1]["type"] == "gemini" and not turn[-1].get("toolCalls")
    assert parts(turn[-1]) and all(set(part) == {"text"} and isinstance(part["text"], str) for part in parts(turn[-1]))
    assert any(part["text"].strip() for part in parts(turn[-1]))
    return turn


def file_turn(rows, session, expected):
    turn = current_turn(rows, session)
    assert parts(turn[-1]) == [{"text": "done"}]
    calls = [(index, tool) for index, row in enumerate(turn) for tool in row.get("toolCalls", [])]
    render = [(index, tool) for index, tool in calls if tool["name"] == "mcp_report_render"]
    assert len(render) == 1 and render[0][1]["args"] == expected
    activated = [(index, tool) for index, tool in calls if tool["name"] == "activate_skill"]
    assert len(calls) == 1 + len(activated) and len(activated) <= 1
    if activated:
        assert "policy" in expected and activated[0][0] < render[0][0] and activated[0][1]["args"] == {"name": "pinned-report"}
        output = activated[0][1]["result"][0]["functionResponse"]["response"]["output"]
        assert output.startswith('<activated_skill name="pinned-report">\n') and "SKILL_POLICY=" + expected["policy"] in output
        result_position, _ = successful_results(turn)[activated[0][1]["id"]]
        assert result_position < render[0][0], "the current Skill must finish loading before render"
    else:
        assert "policy" not in expected
    for index, tool in calls:
        assert tool["status"] == "success" and "error" not in tool
        results = [(position, part["functionResponse"]) for position, row in enumerate(turn) if row["type"] == "user"
                   for part in parts(row) if "functionResponse" in part and part["functionResponse"].get("id") == tool["id"]]
        assert len(results) == 1 and index < results[0][0] < len(turn) - 1
        assert results[0][1]["name"] == tool["name"] and tool["result"] == [{"functionResponse": results[0][1]}]
    tool = render[0][1]
    assert tool["resultDisplay"] == "written"
    assert tool["result"][0]["functionResponse"]["response"] == {"output": "<untrusted_context>\nwritten\n</untrusted_context>"}
