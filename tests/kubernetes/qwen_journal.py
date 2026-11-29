"""Independent fixed Qwen0.29.0 native journal oracle; no native execution."""
import copy
import hashlib
import io
import json
import math
from pathlib import PurePosixPath
import re
import tarfile
import uuid

BASE = {'uuid', 'parentUuid', 'sessionId', 'timestamp', 'type', 'cwd', 'version', 'provenance'}
EXTRA = {'user': {'message', 'promptId', 'executionContext'}, 'assistant': {'message', 'model', 'usageMetadata', 'contextWindowSize'},
         'tool_result': {'message', 'toolCallResult'}, 'system': {'subtype', 'systemPayload', 'message'}}


def decode(raw):
    def unique(pairs):
        result = {}
        for key, value in pairs:
            assert key not in result and not key.startswith('$'), 'duplicate/unknown native control'
            result[key] = value
        return result
    def finite(text):
        value = float(text)
        assert math.isfinite(value)
        return value
    return json.loads(raw, object_pairs_hook=unique, parse_float=finite,
                      parse_constant=lambda _: (_ for _ in ()).throw(AssertionError('nonfinite native JSON')))


def identity(value):
    assert isinstance(value, str) and str(uuid.UUID(value)) == value
    return value


def absolute(value):
    assert isinstance(value, str) and value.startswith('/') and str(PurePosixPath(value)) == value
    assert '..' not in PurePosixPath(value).parts and not any(ord(c) < 32 for c in value)
    return value


def records(raw):
    assert isinstance(raw, bytes) and 0 < len(raw) <= 16 << 20 and raw.endswith(b'\n') and b'\r' not in raw
    lines = raw.splitlines()
    assert 0 < len(lines) <= 50000 and all(lines)
    return [decode(line) for line in lines]


def project_slug(cwd):
    # Native JS regex replaces UTF-16 code units, including both surrogate
    # halves of an astral character. This is a format rule, not CLI coverage.
    units = cwd.encode('utf-16-le')
    return ''.join(chr(unit) if 48 <= unit <= 57 or 65 <= unit <= 90 or 97 <= unit <= 122 else '-'
                   for unit in (units[i] | units[i + 1] << 8 for i in range(0, len(units), 2)))


def unpack(raw, session):
    identity(session)
    assert isinstance(raw, bytes) and len(raw) <= 32 << 20
    files = []
    with tarfile.open(fileobj=io.BytesIO(raw), mode='r:') as archive:
        names = set()
        total = 0
        for index, item in enumerate(archive):
            assert index < 8, "too many native archive members"
            total += item.size
            assert total <= 16 << 20 and (not item.isdir() or item.size == 0)
            p = PurePosixPath(item.name)
            assert item.name not in names and not p.is_absolute() and '..' not in p.parts and str(p) == item.name
            names.add(item.name)
            assert item.isdir() or item.isfile(), 'unknown native archive control/link'
            if item.isfile():
                assert item.size <= 16 << 20
                files.append((p, archive.extractfile(item).read()))
        assert len(files) == 1, 'Qwen archive must contain only the selected native transcript'
        path, wire = files[0]
        # Sessions root is the native .qwen/projects directory.
        parts = path.parts
        assert len(parts) == 3 and parts[1:] == ('chats', session + '.jsonl')
        assert all(str(PurePosixPath(name)) == name and (name == str(path) or str(path).startswith(name + '/')) for name in names)
    events = records(wire)
    cwd = absolute(events[0]['cwd'])
    assert parts[0] == project_slug(cwd), 'Qwen project does not belong to original controller'
    return events, wire


def skill_body(manifest):
    assert isinstance(manifest, bytes) and len(manifest) <= 256 << 10
    match = re.fullmatch(rb'---\n(.*?)\n---\n(.*)', manifest, re.S)
    assert match
    headers = dict(line.split(':', 1) for line in match[1].decode().splitlines())
    assert headers['name'].strip() == 'pinned-report'
    return match[2].decode()


def native_question(text, session, manifest=None):
    if not text.startswith('Base directory for this skill: '):
        return text
    prefix, rest = text.split('\n', 1)
    directory = absolute(prefix.removeprefix('Base directory for this skill: '))
    assert directory.endswith('/.qwen/extensions/agentmoor-pins/skills/pinned-report')
    intro = 'Important: ALWAYS resolve absolute paths from this base directory when working with skills.\n\n'
    assert rest.startswith(intro)
    rest = rest[len(intro):]
    slash = '\n/agentmoor-pins:pinned-report '
    body, invocation = rest.split(slash, 1)
    assert manifest is not None and body == skill_body(manifest) + '\n', 'native Skill differs from actual frozen pin'
    question, trailer = invocation.split('\n\nYour invocation arguments have been written verbatim', 1)
    argsfile = '.qwen/tmp/s-' + session + '/qwen-skill-args-agentmoor-pins_pinned-report.txt'
    assert '<skill-args-file>' + argsfile + '</skill-args-file>' in trailer
    assert trailer.endswith('<skill-args>' + question + '</skill-args>\n')
    return question


def journal(events, session, mode, expected_skill_manifest=None):
    assert mode in {'text', 'file', 'skill'}
    ids, calls, users, prompts = set(), set(), set(), set()
    current, head, cwd, model = None, None, None, None
    turns = []
    for row in events:
        kind = row.get('type')
        assert kind in EXTRA and BASE <= set(row) and set(row) <= BASE | EXTRA[kind]
        event_id = identity(row['uuid'])
        assert event_id not in ids and row['parentUuid'] == head and row['sessionId'] == session and row['version'] == '0.29.0'
        ids.add(event_id); head = event_id
        assert isinstance(row['timestamp'], str) and row['timestamp']
        path = absolute(row['cwd'])
        cwd = cwd or path
        assert path == cwd, 'Qwen history changed logical controller'
        assert row['provenance'] == {'user': 'real_user', 'assistant': 'assistant_output', 'tool_result': 'tool_result', 'system': 'system'}[kind]
        if kind == 'system':
            subtype = row['subtype']
            assert subtype in {'session_workflow_mode', 'attribution_snapshot', 'permission_context_snapshot', 'ui_telemetry'}
            assert set(row) == BASE | ({'subtype', 'message'} if subtype == 'permission_context_snapshot' else {'subtype', 'systemPayload'})
            payload = row.get('systemPayload', {})
            if subtype == 'session_workflow_mode':
                assert len(ids) == 1 and payload == {'enabled': False}
            elif subtype == 'attribution_snapshot':
                assert set(payload) == {'snapshot'}
                snapshot = payload['snapshot']
                assert set(snapshot) == {'type', 'version', 'surface', 'fileStates', 'promptCount', 'promptCountAtLastCommit'}
                assert all(type(snapshot[k]) is int and 0 <= snapshot[k] <= 50000 for k in ('promptCount', 'promptCountAtLastCommit'))
                assert snapshot['type'] == 'attribution-snapshot' and snapshot['version'] == 1 and snapshot['surface'] == 'cli' and snapshot['fileStates'] == {}
            elif subtype == 'permission_context_snapshot':
                message = row['message'];part, = message['parts']
                assert message['role'] == 'user' and set(part) == {'text', 'partMetadata'} and part['partMetadata'] == {'qwen-code:permission-context': current['approval']} and isinstance(part['text'], str)
            else:
                assert set(payload) == {'uiEvent'}
                event = payload['uiEvent'];name = event['event.name']
                assert name in {'request_lifecycle', 'qwen-code.api_response', 'qwen-code.tool_call'}
                assert current
                for flag in ('status', 'execution_status', 'outcome'):
                    if flag in event: assert event[flag] == 'success'
                if 'success' in event: assert event['success'] is True
                if 'sessionId' in event: assert event['sessionId'] == session
                if 'promptId' in event: assert event['promptId'] == current['prompt']
                if 'prompt_id' in event: assert event['prompt_id'] == current['prompt']
                if 'model' in event:
                    assert event['model'] == current['model']
                if name == 'qwen-code.api_response': assert event['status_code'] == 200
            continue
        message = row['message']
        assert set(message) == {'role', 'parts'} and isinstance(message['parts'], list) and message['parts']
        parts = message['parts']
        if kind == 'user':
            assert current is None or current['final'] is not None and current['pending'] is None
            assert row['uuid'] not in users; users.add(row['uuid'])
            assert message['role'] == 'user' and len(parts) == 1 and set(parts[0]) == {'text'}
            question = parts[0]['text'];assert isinstance(question, str) and question.strip()
            context = row['executionContext'];assert set(context) == {'modelId', 'authType', 'approvalMode'} and context['authType'] == 'openai' and context['approvalMode'] == ('auto' if mode == 'skill' else 'default')
            model = model or context['modelId'];assert context['modelId'] == model
            assert re.fullmatch(re.escape(session) + r'########[0-9]+', row['promptId'])
            assert row['promptId'] not in prompts
            prompts.add(row['promptId'])
            plain = native_question(question, session, expected_skill_manifest)
            if mode == 'skill': assert plain != question, 'current turn lacks native Skill expansion'
            else: assert plain == question
            current = {'question': plain, 'expanded_question': question, 'prompt': row['promptId'], 'model': model, 'approval': context['approvalMode'], 'pending': None, 'calls': [], 'final': None, 'assistant': [], 'results': []}
            turns.append(current)
        elif kind == 'assistant':
            assert current and current['final'] is None and current['pending'] is None and message['role'] == 'model' and row['model'] == model
            if 'contextWindowSize' in row:
                assert type(row['contextWindowSize']) is int and 0 < row['contextWindowSize'] <= 10000000
            if 'usageMetadata' in row:
                usage = row['usageMetadata']
                assert set(usage) <= {'promptTokenCount', 'candidatesTokenCount', 'thoughtsTokenCount', 'totalTokenCount', 'cachedContentTokenCount'}
                assert all(type(v) is int and 0 <= v <= 10000000 for v in usage.values())
                assert usage.get('thoughtsTokenCount', 0) == 0 and usage.get('cachedContentTokenCount', 0) <= usage.get('promptTokenCount', 0)
                assert usage['totalTokenCount'] == usage['promptTokenCount'] + usage['candidatesTokenCount']
            text = [];call = None
            for part in parts:
                if set(part) == {'text'}:assert isinstance(part['text'], str);text.append(part['text'])
                else:
                    assert set(part) == {'functionCall'} and call is None and mode != 'text'
                    call = part['functionCall'];assert set(call) == {'id', 'name', 'args'} and call['name'] == 'mcp__report__render' and isinstance(call['args'], dict)
                    assert call['id'] not in calls and isinstance(call['id'], str) and call['id'];calls.add(call['id'])
            current['assistant'].append(parts)
            if call: current['pending'] = call
            else:assert ''.join(text).strip();current['final'] = ''.join(text)
        else:
            assert current and current['pending'] and current['final'] is None and message['role'] == 'user' and len(parts) == 1
            call = current['pending'];response = parts[0]['functionResponse']
            receipt = row['toolCallResult']
            assert set(parts[0]) == {'functionResponse'} and set(response) == {'id', 'name', 'response'}
            assert set(receipt) == {'callId', 'status', 'resultDisplay', 'executionStatus'}
            assert receipt['callId'] == response['id'] == call['id'] and response['name'] == call['name']
            assert receipt['status'] == receipt['executionStatus'] == 'success' and not receipt.get('error')
            output = response['response'];assert set(output) == {'output'} and isinstance(output['output'], str) and output['output']
            assert output['output'] == receipt['resultDisplay'], 'durable model output differs from native tool receipt'
            current['calls'].append(call);current['results'].append(output['output']);current['pending'] = None
    assert events[0]['type'] == 'system' and events[0]['subtype'] == 'session_workflow_mode'
    assert current and current['final'] and current['pending'] is None and events[-1]['type'] == 'assistant'
    if mode == 'text': assert all(not turn['calls'] for turn in turns)
    return {'turn': current, 'turns': turns, 'model': model, 'cwd': cwd, 'mode': mode}


def current_turn(raw, session):
    events, wire = unpack(raw, session)
    proof = journal(events, session, 'text');proof['raw_events_bytes'] = wire
    return proof


def file_turn(raw, session, arguments, expected_skill_manifest=None):
    events, wire = unpack(raw, session)
    proof = journal(events, session, 'skill' if 'policy' in arguments else 'file', expected_skill_manifest)
    call, = proof['turn']['calls']
    assert call['args'] == arguments
    assert proof['turn']['results'] == ['written'] and proof['turn']['final'] == 'done'
    proof['raw_events_bytes'] = wire
    return proof


def check_stdout(raw, proof, session):
    rows = records(raw)
    assert rows and all(row.get('session_id') == session for row in rows)
    assert len({identity(row['uuid']) for row in rows}) == len(rows)
    assert all(row['type'] in {'system', 'stream_event', 'assistant', 'user', 'result'} for row in rows)
    initial = [row for row in rows if row['type'] == 'system'];assert len(initial) == 1
    init = initial[0];assert init['subtype'] == 'init' and init['qwen_code_version'] == '0.29.0' and init['model'] == proof['model'] and init['cwd'] == proof['cwd'] and init['permission_mode'] == proof['turn']['approval']
    names = [] if proof['mode'] == 'text' else ['mcp__report__render']
    assert init['tools'] == names and init['mcp_servers'] == ([] if not names else [{'name': 'report', 'status': 'connected'}])
    for row in rows:
        if row['type'] == 'stream_event':
            assert row['parent_tool_use_id'] is None and row['event'] == {'type': 'goal_state', 'goal_state': {'v': 2, 'goal': None, 'activity': 'idle'}}
        if row['type'] in {'assistant', 'user'}:
            assert row['parent_tool_use_id'] is None and row['message']['role'] == row['type']
            if row['type'] == 'assistant': assert row['message']['model'] == proof['model']
    terminal = rows[-1];assert terminal['type'] == 'result' and terminal['subtype'] == 'success' and terminal['is_error'] is False and terminal['permission_denials'] == [] and terminal['result'] == proof['turn']['final']
    expected = []
    for parts in proof['turn']['assistant']:
        out = []
        for part in parts:
            if 'text' in part:out.append({'type': 'text', 'text': part['text']})
            else:
                c = part['functionCall'];out.append({'type': 'tool_use', 'id': c['id'], 'name': c['name'], 'input': c['args']})
        expected.append(out)
    actual = [row['message']['content'] for row in rows if row['type'] == 'assistant']
    assert actual == expected, 'stdout does not match current durable assistant content/calls'
    results = [part for row in rows if row['type'] == 'user' for part in row['message']['content']]
    assert len(results) == len(proof['turn']['calls'])
    for part, call, text in zip(results, proof['turn']['calls'], proof['turn']['results']):
        assert part == {'type': 'tool_result', 'tool_use_id': call['id'], 'is_error': False, 'content': text}
