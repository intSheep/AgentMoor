#!/usr/bin/env python3
"""Submit one text task, download it, then continue twice through public HTTP."""

import argparse
import importlib.util
import hashlib
import ipaddress
import json
import math
from pathlib import Path
import re
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid


def load_state():
    for path in (Path(__file__).resolve().parents[1] / 'client_state.py', Path(__file__).with_name('client_state.py')):
        if path.is_file():
            module = sys.modules.get('agentmoor_client_state')
            if module is not None: return module
            spec = importlib.util.spec_from_file_location('agentmoor_client_state', path)
            module = importlib.util.module_from_spec(spec); sys.modules[spec.name] = module; spec.loader.exec_module(module)
            return module
    raise RuntimeError('client_state.py must be installed beside the client or in its examples parent')

_state = load_state()


MAX_JSON = 1 << 20
MAX_ARTIFACT = 8 << 20
COMPONENT = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,127}\Z")


class ClientError(Exception):
    def __init__(self, message, status=None):
        super().__init__(message); self.status = status


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, request, fp, code, message, headers, newurl):
        raise ClientError("HTTP redirect refused")


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ClientError("duplicate JSON member")
        result[key] = value
    return result


class Client:
    def __init__(self, endpoint, token, ca=None):
        url = urllib.parse.urlsplit(endpoint)
        try:
            loopback = ipaddress.ip_address(url.hostname or "").is_loopback
        except ValueError:
            loopback = url.hostname == "localhost"
        if (not url.hostname or url.username is not None or url.password is not None
                or url.path not in ("", "/") or url.query or url.fragment
                or (url.scheme != "https" and not (url.scheme == "http" and loopback))):
            raise ClientError("use an HTTPS endpoint without a path; HTTP is only for loopback tests")
        if not token or any(character.isspace() for character in token):
            raise ClientError("missing or malformed submit credential")
        self.endpoint = endpoint.rstrip("/")
        self.token = token
        context = ssl.create_default_context(cafile=ca)
        self.http = urllib.request.build_opener(
            urllib.request.ProxyHandler({}), NoRedirect(),
            urllib.request.HTTPSHandler(context=context))

    def request(self, method, path, value=None, limit=MAX_JSON):
        if not path.startswith("/") or path.startswith("//"):
            raise ClientError("invalid API path")
        data = value if isinstance(value, bytes) else None if value is None else json.dumps(value).encode()
        request = urllib.request.Request(self.endpoint + path, data=data, method=method,
                                         headers={"Authorization": "Bearer " + self.token,
                                                  "Content-Type": "application/json"})
        try:
            with self.http.open(request, timeout=30) as response:
                data = response.read(limit + 1)
        except urllib.error.HTTPError as error:
            # Do not log credentials, server bodies, or attempt to interpret all
            # 409s as a retryable checkpoint response.
            status = error.code
            error.close()
            raise ClientError(f"{method} {path.split('?')[0]}: HTTP {status}", status) from None
        if len(data) > limit:
            raise ClientError("response exceeds example download limit")
        return data

    def json(self, method, path, value=None):
        try:
            value = json.loads(self.request(method, path, value), object_pairs_hook=unique_object)
        except (ValueError, UnicodeError):
            raise ClientError("invalid JSON response") from None
        if not isinstance(value, dict):
            raise ClientError("expected a JSON object")
        return value

    def wait(self, route, timeout, interval):
        deadline = time.monotonic() + timeout
        while True:
            record = self.json("GET", route)
            state = record.get("state")
            if state == "succeeded":
                return record
            if state in ("failed", "cancelled", "interrupted"):
                raise ClientError(f"task ended as {state}; inspect its record and operator logs")
            if state not in ("queued", "running", "cancelling"):
                raise ClientError("unknown task state")
            if time.monotonic() >= deadline:
                raise ClientError("poll deadline reached; the server task was not automatically cancelled")
            time.sleep(min(interval, max(0, deadline - time.monotonic())))

    def download(self, record, turn):
        artifact_id = ("turns/" + turn + "/" if turn else "") + "out/reply.txt"
        refs = [ref for ref in record.get("assets", [])
                if ref.get("kind") == "artifact" and ref.get("id") == artifact_id]
        if len(refs) != 1:
            raise ClientError("missing or duplicate reply artifact")
        ref = refs[0]
        version, digest = ref.get("version"), ref.get("sha256")
        if type(version) is not int or version <= 0 or not isinstance(digest, str) or not re.fullmatch(r"[a-f0-9]{64}", digest):
            raise ClientError("invalid artifact revision")
        path = "/v1/content?" + urllib.parse.urlencode(
            {"id": artifact_id, "kind": "artifact", "version": version})
        if ref.get("content_path") != path:
            raise ClientError("artifact content path does not match its fixed revision")
        data = self.request("GET", path, limit=MAX_ARTIFACT)
        if hashlib.sha256(data).hexdigest() != digest:
            raise ClientError("artifact SHA-256 mismatch")
        return ref, data


TEXT_SPEC = {"mode": "text-turn.v1", "instruction": "Total amount_cents by region. Return the totals and briefly explain your calculation.",
             "input": "region,amount_cents\neast,105\nwest,31\neast,-7\n", "output": "reply.txt"}
TEXT_QUESTIONS = ["Explain how you calculated east, using the original input.",
                  "What are the original east and west totals together? Use the original conversation."]


def poll_saved(client, journal, index, request, timeout, interval):
    saved = journal.data['records'].get(str(index))
    if saved is not None:
        _state.record(saved, journal.intent, index, request)
        return saved
    route = request['path']
    try: row = client.json('GET', route)
    except ClientError as error:
        if error.status != 404: raise
        if index:
            latest = client.json('GET', '/v1/tasks/' + journal.intent['task'] + '/checkpoint')
            _state.require(_state.same_checkpoint(latest, request['expected_parent']), 'saved parent is no longer current; request was not resubmitted')
        row = client.json('PUT', route, request['body'].encode())
    deadline = time.monotonic() + timeout
    while True:
        _state.record(row, journal.intent, index, request)
        if row['state'] in _state.TERMINAL:
            journal.freeze_record(index, row); return row
        if time.monotonic() >= deadline: raise ClientError('poll deadline reached; use --resume with this directory')
        time.sleep(min(interval, max(0, deadline - time.monotonic())))
        row = client.json('GET', route)


def run(args):
    _state.require(all(math.isfinite(v) and v > 0 for v in (args.timeout, args.interval)), 'timeout and interval must be positive')
    token = _state.credential(args.token_file)
    resume = getattr(args, 'resume', None)
    if resume:
        journal = _state.State(resume, 'text')
    else:
        _state.require(args.endpoint, '--endpoint required for a new run')
        task = args.task or 'report-job'
        client = Client(_state.endpoint(args.endpoint), token, args.ca)
        current = _state.scope(client.json('GET', '/v1/context'))
        intent = {'schema': 'agentmoor.client-intent.v1', 'client': 'text', 'endpoint': client.endpoint,
                  'task': task, 'scope': current, 'spec': TEXT_SPEC,
                  'turns': [{'id': str(uuid.uuid4()), 'message': q} for q in TEXT_QUESTIONS], 'source': None}
        journal = _state.State(args.output_dir, 'text', intent)
    with journal:
        intent = journal.intent
        if args.endpoint is not None: _state.require(_state.endpoint(args.endpoint) == intent['endpoint'], 'endpoint differs from saved intent')
        if args.task is not None: _state.require(args.task == intent['task'], 'task differs from saved intent')
        _state.require(intent['spec'] == TEXT_SPEC and [q['message'] for q in intent['turns']] == TEXT_QUESTIONS, 'saved example business request changed')
        client = Client(intent['endpoint'], token, args.ca)
        _state.require(_state.scope(client.json('GET', '/v1/context')) == intent['scope'], 'credential scope differs from saved intent')
        journal.publish('requests.json', _state.encode({'task': intent['task'], 'spec': intent['spec'], 'turns': intent['turns']}))
        receipts = []
        for index in range(1 + len(intent['turns'])):
            parent = journal.data['receipts'][str(index - 1)]['checkpoint'] if index else None
            body = {'session_id': parent['session_id'], 'message': intent['turns'][index - 1]['message'], 'expected_parent': parent} if index else intent['spec']
            request = journal.prepare(index, body, parent)
            row = poll_saved(client, journal, index, request, args.timeout, args.interval)
            if row['state'] != 'succeeded':
                journal.finish(index, [], None)
                print('task ended as ' + row['state'] + '; original request preserved', file=sys.stderr); return 2
            cp = _state.record_checkpoint(row, intent, index, request)
            turn_id = intent['turns'][index - 1]['id'] if index else ''
            artifact_id = ('turns/' + turn_id + '/' if index else '') + 'out/reply.txt'
            refs = [r for r in row.get('assets', []) if r['kind'] == 'artifact' and r['id'] == artifact_id]
            _state.require(len(refs) == 1, 'missing or duplicate reply artifact'); ref = refs[0]
            name = f'{index + 1:02d}-reply.txt'; raw = journal.cached(name, ref['sha256'], MAX_ARTIFACT)
            if raw is None:
                raw = client.request('GET', ref['content_path'], limit=MAX_ARTIFACT)
                _state.require(_state.sha(raw) == ref['sha256'], 'artifact SHA-256 mismatch')
                journal.publish(name, raw)
            journal.finish(index, [name], cp)
            receipts.append({'turn_id': turn_id, 'session_id': cp['session_id'], 'artifact': ref, 'checkpoint': cp, 'file': name})
            print(f'round {index + 1}: succeeded; {name}; session {cp["session_id"]}', flush=True)
        journal.publish('receipts.json', _state.encode(receipts))
        print('Downloaded three checksum-verified replies. Check their answers before using them.')
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--endpoint'); parser.add_argument('--token-file', required=True)
    parser.add_argument('--ca', help='public platform CA PEM; default is system trust'); parser.add_argument('--task')
    group = parser.add_mutually_exclusive_group(required=True)
    group.add_argument('--output-dir', help='new private directory'); group.add_argument('--resume', help='existing directory created by this journal version')
    parser.add_argument('--timeout', type=float, default=900); parser.add_argument('--interval', type=float, default=1)
    args = parser.parse_args()
    try: return run(args)
    except (ClientError, _state.StateError, OSError, urllib.error.URLError, ValueError, KeyError, TypeError) as error:
        message = 'transport failed; use --resume with the saved directory' if isinstance(error, urllib.error.URLError) else str(error)
        print('first-task: ' + message, file=sys.stderr); return 1


if __name__ == '__main__': sys.exit(main())
