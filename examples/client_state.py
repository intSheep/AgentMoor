"""Bounded, private data journal for the two HTTP examples; never executes content."""
import fcntl
import hashlib
import json
import math
import os
from pathlib import Path, PurePosixPath
import re
import stat
import urllib.parse
import uuid

MAX_FILE = 64 << 20
MAX_CONTROL = 8 << 20
MAX_FILES = 512
MAX_TOTAL = 1 << 30
COMPONENT = re.compile(r'[A-Za-z0-9][A-Za-z0-9._-]{0,127}\Z')
DIGEST = re.compile(r'[a-f0-9]{64}\Z')
TERMINAL = {'succeeded', 'failed', 'cancelled', 'interrupted'}

class StateError(Exception):
    pass

def require(ok, message):
    if not ok:
        raise StateError(message)

def sha(raw):
    return hashlib.sha256(raw).hexdigest()

def encode(value):
    return (json.dumps(value, sort_keys=True, separators=(',', ':'), ensure_ascii=False, allow_nan=False) + '\n').encode()

def decode(raw):
    def unique(pairs):
        result = {}
        for key, value in pairs:
            require(key not in result, 'duplicate JSON field')
            result[key] = value
        return result
    def finite(text):
        value = float(text)
        require(math.isfinite(value), 'nonfinite JSON number')
        return value
    try:
        return json.loads(raw, object_pairs_hook=unique, parse_float=finite,
                          parse_constant=lambda _: require(False, 'nonfinite JSON number'))
    except (ValueError, UnicodeError):
        raise StateError('invalid JSON data') from None

def keys(value, required, optional=()):
    require(isinstance(value, dict) and set(required) <= value.keys() <= set(required) | set(optional), 'missing or unknown journal/protocol field')

def relative(name):
    require(isinstance(name, str) and 0 < len(name.encode()) <= 1024, 'invalid relative filename')
    p = PurePosixPath(name)
    require(not p.is_absolute() and str(p) == name and all(x not in ('', '.', '..') for x in p.parts)
            and all(COMPONENT.fullmatch(x) for x in p.parts) and '\\' not in name and '\x00' not in name, 'unsafe relative filename')
    return p.parts

def endpoint(value):
    try:
        url = urllib.parse.urlsplit(value)
        require(url.scheme in ('https', 'http') and url.hostname and url.username is None and url.password is None
                and url.path in ('', '/') and not url.query and not url.fragment, 'invalid saved endpoint')
        host = url.hostname.lower(); port = url.port
    except (ValueError, TypeError): raise StateError('invalid saved endpoint') from None
    if ':' in host: host = '[' + host + ']'
    if port is not None and port != (443 if url.scheme == 'https' else 80): host += ':' + str(port)
    return url.scheme + '://' + host

def remote_path(value, limit):
    # Match asset.SafePath (io/fs.ValidPath plus its exact forbidden bytes).
    # Remote identities are only API data, never local output filenames.
    require(isinstance(value, str), 'invalid remote identity')
    try: size = len(value.encode('utf-8'))
    except UnicodeError: raise StateError('remote identity is not valid UTF-8') from None
    require(0 < size <= limit and value != '.' and all(part not in ('', '.', '..') for part in value.split('/'))
            and not any(c in value for c in '\\:\x00\r\n'), 'invalid remote identity')
    return value

def ref(value, kind=None):
    keys(value, {'kind', 'id', 'version', 'sha256', 'content_path'})
    require(value['kind'] in ('artifact', 'workspace', 'session', 'skill') and (kind is None or value['kind'] == kind), 'invalid asset kind')
    remote_path(value['id'], 4096)
    require(type(value['version']) is int and value['version'] > 0 and isinstance(value['sha256'], str) and DIGEST.fullmatch(value['sha256']), 'invalid asset revision')
    path = '/v1/content?' + urllib.parse.urlencode({'id': value['id'], 'kind': value['kind'], 'version': value['version']})
    require(value['content_path'] == path, 'asset path does not match its exact revision')
    return value

def pins(value):
    require(isinstance(value, list) and len(value) <= 16, 'invalid Skill pins')
    seen = set()
    for pin in value:
        keys(pin, {'name', 'source'})
        require(isinstance(pin['name'], str) and re.fullmatch(r'[a-z0-9][a-z0-9_-]{0,63}', pin['name']) and pin['name'] not in seen, 'invalid or duplicate Skill pin')
        seen.add(pin['name']); ref(pin['source'], 'skill')
    return value

def checkpoint(value):
    keys(value, {'session_id', 'session', 'workspace'}, {'skills'})
    remote_path(value['session_id'], 128)
    ref(value['session'], 'session'); ref(value['workspace'], 'workspace'); pins(value.get('skills', []))
    return value

def same_checkpoint(a, b):
    checkpoint(a); checkpoint(b)
    return {**a, 'skills': a.get('skills', [])} == {**b, 'skills': b.get('skills', [])}

def scope(context):
    require(isinstance(context, dict) and 'scope' in context, 'missing credential scope')
    value = context['scope']; keys(value, {'tenant', 'project', 'runtime', 'adapter'})
    require(all(isinstance(x, str) and COMPONENT.fullmatch(x) for x in value.values()), 'invalid credential scope')
    return value

def record(value, intent, index, request):
    keys(value, {'id', 'state', 'spec'}, {'turn_id', 'parent', 'deadline', 'assets', 'skills', 'error', 'diagnostics', 'execution_policy'})
    require(value['id'] == intent['task'] and value.get('turn_id', '') == (intent['turns'][index - 1]['id'] if index else ''), 'task or turn identity changed')
    require(value['state'] in TERMINAL | {'queued', 'running', 'cancelling'}, 'unknown task state')
    expected = decode(request['body'])
    if index:
        wanted = {'instruction': expected['message'], 'input': '', 'output': intent['spec']['output']}
        if intent['client'] == 'code': wanted['mode'] = 'code-turn.v1'
        actual = dict(value['spec'])
        if actual.get('mode') == '': actual.pop('mode', None)
        require(actual == wanted and same_checkpoint(value.get('parent'), expected['expected_parent']), 'continuation spec or full parent changed')
    else:
        require(value['spec'] == expected and 'parent' not in value, 'immutable task spec changed')
    assets = value.get('assets', [])
    require(isinstance(assets, list) and len(assets) <= 130, 'invalid result assets')
    seen = set()
    for asset in assets:
        ref(asset); key = (asset['kind'], asset['id'])
        require(key not in seen, 'duplicate result asset'); seen.add(key)
    pins(value.get('skills', []))
    if value.get('diagnostics'): ref(value['diagnostics'], 'artifact')
    if value['state'] in TERMINAL - {'succeeded'}:
        require(not assets, 'failed task advertised successful assets')
    return value

def record_checkpoint(value, intent, index, request):
    record(value, intent, index, request); require(value['state'] == 'succeeded', 'no successful checkpoint')
    prefix = 'turns/' + intent['turns'][index - 1]['id'] + '/' if index else ''
    sessions = [x for x in value.get('assets', []) if x['kind'] == 'session']
    workspaces = [x for x in value.get('assets', []) if x['kind'] == 'workspace']
    require(len(sessions) == len(workspaces) == 1 and sessions[0]['id'].startswith(prefix) and workspaces[0]['id'] == prefix + 'root', 'checkpoint not bound to this successful record')
    sid = sessions[0]['id'][len(prefix):]
    cp = {'session_id': sid, 'session': sessions[0], 'workspace': workspaces[0]}
    if value.get('skills'): cp['skills'] = value['skills']
    checkpoint(cp)
    if index:
        parent = decode(request['body'])['expected_parent']
        require(sid == parent['session_id'] and cp.get('skills', []) == parent.get('skills', []), 'session or pinned Skills changed')
    return cp

def read_external(path, limit=MAX_FILE):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    try:
        before = os.fstat(fd); require(stat.S_ISREG(before.st_mode) and 0 <= before.st_size <= limit, 'file exceeds bound or is not regular')
        with os.fdopen(os.dup(fd), 'rb') as stream: raw = stream.read(limit + 1)
        after = os.fstat(fd)
        require(len(raw) == before.st_size and (before.st_ino, before.st_mtime_ns, before.st_size) == (after.st_ino, after.st_mtime_ns, after.st_size), 'file changed while reading')
        return raw
    finally: os.close(fd)

def credential(path):
    try: value = read_external(path, 64 << 10).decode('utf-8').strip()
    except UnicodeError: raise StateError('credential file is not UTF-8 text') from None
    require(value and not any(c.isspace() for c in value), 'missing or malformed credential')
    return value

def _after_publish(relative_name):
    """No-op fault seam for data-only tests; no CLI/environment test switch."""

class State:
    def __init__(self, directory, client, intent=None):
        path = Path(os.path.abspath(directory))
        # macOS's standard /tmp alias is canonicalized, not user-controlled links.
        if str(path).startswith('/tmp/') and os.path.realpath('/tmp') == '/private/tmp': path = Path('/private' + str(path))
        if str(path).startswith('/var/') and os.path.realpath('/var') == '/private/var': path = Path('/private' + str(path))
        self.path = path; self.fd = self.lock = None; self.disk_sha = None
        parent = os.open('/', os.O_RDONLY | os.O_DIRECTORY)
        try:
            for part in path.parts[1:-1]:
                nxt = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent); os.close(parent); parent = nxt
            if intent is not None: os.mkdir(path.name, 0o700, dir_fd=parent)
            self.fd = os.open(path.name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
        finally: os.close(parent)
        try:
            info = os.fstat(self.fd)
            require(info.st_uid == os.geteuid() and stat.S_IMODE(info.st_mode) == 0o700, 'journal directory must be private mode0700')
            if intent is None:
                try:
                    for name in ('intent.json', 'run.json'):
                        require(stat.S_ISREG(os.stat(name, dir_fd=self.fd, follow_symlinks=False).st_mode), 'resume journal is not regular')
                except FileNotFoundError:
                    raise StateError('directory has no verifiable resume journal; old directories cannot be imported') from None
            self.lock = os.open('.lock', os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW | os.O_NONBLOCK, 0o600, dir_fd=self.fd)
            self._regular(self.lock, 0)
        except BaseException:
            self.close(); raise
        try: fcntl.flock(self.lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError: self.close(); raise StateError('another client holds this journal lock') from None
        try:
            if intent is not None:
                self.intent = intent; self._validate_intent(client)
                self._exclusive('intent.json', encode(intent))
                self.data = {'schema': 'agentmoor.client-state.v1', 'intent_sha256': sha(encode(intent)), 'requests': {}, 'records': {}, 'receipts': {}, 'files': {}, 'upload': None}
                self.save()
            else:
                try:
                    raw = self._read('intent.json', MAX_CONTROL); self.intent = decode(raw); self._validate_intent(client)
                    state_raw = self._read('run.json', MAX_CONTROL); self.data = decode(state_raw); self.disk_sha = sha(state_raw)
                except FileNotFoundError: raise StateError('directory has no verifiable resume journal; old directories cannot be imported') from None
                self._validate(); self._inventory()
            self._discard('run.json.pending', MAX_CONTROL)
        except BaseException: self.close(); raise

    def close(self):
        if self.lock is not None: os.close(self.lock); self.lock = None
        if self.fd is not None: os.close(self.fd); self.fd = None
    def __enter__(self): return self
    def __exit__(self, *args): self.close()

    def _regular(self, fd, limit):
        v = os.fstat(fd)
        require(stat.S_ISREG(v.st_mode) and v.st_uid == os.geteuid() and stat.S_IMODE(v.st_mode) == 0o600 and 0 <= v.st_size <= limit and v.st_nlink in (1, 2), 'nonprivate or unbounded journal file')
        return v
    def _parent(self, name, create=False):
        parts = relative(name); fd = os.dup(self.fd)
        try:
            for part in parts[:-1]:
                if create:
                    try: os.mkdir(part, 0o700, dir_fd=fd)
                    except FileExistsError: pass
                nxt = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
                require(stat.S_IMODE(os.fstat(nxt).st_mode) == 0o700, 'download directory is not private')
                os.close(fd); fd = nxt
            return fd, parts[-1]
        except BaseException: os.close(fd); raise
    def _read(self, name, limit):
        parent, leaf = self._parent(name)
        try:
            fd = os.open(leaf, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=parent)
            try:
                before = self._regular(fd, limit)
                with os.fdopen(os.dup(fd), 'rb') as stream: raw = stream.read(limit + 1)
                after = os.fstat(fd)
                require(len(raw) == before.st_size and (before.st_ino, before.st_mtime_ns, before.st_size) == (after.st_ino, after.st_mtime_ns, after.st_size), 'journal file changed while reading')
                return raw
            finally: os.close(fd)
        finally: os.close(parent)
    def _exclusive(self, name, raw):
        require(len(raw) <= MAX_FILE, 'file exceeds example bound')
        parent, leaf = self._parent(name, True)
        try:
            fd = os.open(leaf, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=parent)
            with os.fdopen(fd, 'wb') as stream: stream.write(raw); stream.flush(); os.fsync(stream.fileno())
            os.fsync(parent)
        finally: os.close(parent)
    def _discard(self, name, limit):
        try: self._read(name, limit)
        except FileNotFoundError: return
        parent, leaf = self._parent(name)
        try: os.unlink(leaf, dir_fd=parent); os.fsync(parent)
        finally: os.close(parent)

    def _validate_intent(self, client):
        x = self.intent
        keys(x, {'schema', 'client', 'endpoint', 'task', 'scope', 'spec', 'turns', 'source'})
        require(x['schema'] == 'agentmoor.client-intent.v1' and x['client'] == client and client in ('text', 'code'), 'wrong client journal schema')
        require(isinstance(x['endpoint'], str) and len(x['endpoint']) <= 2048 and endpoint(x['endpoint']) == x['endpoint'] and COMPONENT.fullmatch(x['task']), 'invalid saved endpoint/task')
        require(scope({'scope': x['scope']})['runtime'] == x['task'], 'task does not match credential scope')
        keys(x['spec'], {'mode', 'instruction', 'input', 'output'})
        require(x['spec']['mode'] == ('code-turn.v1' if client == 'code' else 'text-turn.v1') and isinstance(x['spec']['instruction'], str) and 0 < len(x['spec']['instruction'].encode()) <= 8192
                and isinstance(x['spec']['input'], str) and len(x['spec']['input'].encode()) <= 65536 and x['spec']['output'] == ('delivery.tar' if client == 'code' else 'reply.txt'), 'invalid saved spec')
        require(isinstance(x['turns'], list) and len(x['turns']) <= 32, 'too many saved followups')
        seen = set()
        for turn in x['turns']:
            keys(turn, {'id', 'message'})
            try: valid = str(uuid.UUID(turn['id'])) == turn['id'] and uuid.UUID(turn['id']).int != 0
            except (ValueError, TypeError, AttributeError): valid = False
            require(valid and turn['id'] not in seen and isinstance(turn['message'], str) and 0 < len(turn['message'].encode()) <= 8192, 'invalid or duplicate saved followup')
            seen.add(turn['id'])
        if client == 'code':
            keys(x['source'], {'sha256', 'size'}); require(DIGEST.fullmatch(x['source']['sha256']) and type(x['source']['size']) is int and 0 < x['source']['size'] <= MAX_FILE, 'invalid source snapshot')
        else: require(x['source'] is None, 'unexpected text source')

    def _validate(self):
        x = self.data
        keys(x, {'schema', 'integrity', 'intent_sha256', 'requests', 'records', 'receipts', 'files', 'upload'})
        require(x['schema'] == 'agentmoor.client-state.v1' and x['intent_sha256'] == sha(encode(self.intent)) and x['integrity'] == sha(encode({k: v for k, v in x.items() if k != 'integrity'})), 'journal integrity or original intent changed')
        for field in ('requests', 'records', 'receipts'): require(isinstance(x[field], dict) and len(x[field]) <= 33, 'unbounded journal entries')
        require(isinstance(x['files'], dict) and len(x['files']) <= MAX_FILES, 'unbounded journal files')
        total = 0
        for name, meta in x['files'].items():
            relative(name); require(not name.endswith('.pending') and PurePosixPath(name).name not in ('run.json', 'intent.json', '.lock'), 'reserved journal filename')
            keys(meta, {'sha256', 'size'}); require(isinstance(meta['sha256'], str) and DIGEST.fullmatch(meta['sha256']) and type(meta['size']) is int and 0 <= meta['size'] <= MAX_FILE, 'invalid local file receipt')
            total += meta['size']
        require(total <= MAX_TOTAL, 'journal download total exceeds1GiB')
        for key, req in x['requests'].items():
            require(key.isdecimal() and str(int(key)) == key and 0 <= int(key) <= len(self.intent['turns']), 'invalid request index')
            keys(req, {'method', 'path', 'body', 'sha256', 'expected_parent'})
            require(req['method'] == 'PUT' and isinstance(req['body'], str) and len(req['body'].encode()) <= MAX_CONTROL and req['sha256'] == sha(req['body'].encode()), 'saved request bytes changed')
            index = int(key); path = '/v1/tasks/' + self.intent['task'] + ('/turns/' + self.intent['turns'][index - 1]['id'] if index else '')
            body = decode(req['body'])
            if index:
                cp = x['receipts'].get(str(index - 1), {}).get('checkpoint'); checkpoint(cp)
                wanted = {'session_id': cp['session_id'], 'message': self.intent['turns'][index - 1]['message'], 'expected_parent': cp}
                require(same_checkpoint(req['expected_parent'], cp), 'saved expected parent changed')
            else:
                require(req['expected_parent'] is None, 'initial task cannot have parent'); wanted = dict(self.intent['spec'])
                if self.intent['client'] == 'code':
                    require(x['upload'] is not None and x['upload']['ref'] is not None, 'initial source upload incomplete'); wanted['initial_workspace'] = x['upload']['ref']
            require(req['path'] == path and body == wanted and req['body'].encode() == encode(body), 'saved request does not match original plan')
        for key, row in x['records'].items():
            require(key in x['requests'] and row['state'] in TERMINAL, 'invalid frozen terminal record'); record(row, self.intent, int(key), x['requests'][key])
        for key, receipt in x['receipts'].items():
            keys(receipt, {'state', 'checkpoint', 'files', 'record_sha256'})
            require(key in x['records'] and receipt['state'] == x['records'][key]['state'] and receipt['record_sha256'] == sha(encode(x['records'][key])) and isinstance(receipt['files'], list) and len(receipt['files']) <= 16 and len(set(receipt['files'])) == len(receipt['files']) and all(f in x['files'] for f in receipt['files']), 'receipt does not bind original record/files')
            if receipt['state'] == 'succeeded': require(same_checkpoint(receipt['checkpoint'], record_checkpoint(x['records'][key], self.intent, int(key), x['requests'][key])), 'receipt checkpoint changed')
            else: require(receipt['checkpoint'] is None, 'failed receipt has successful checkpoint')
        if x['upload'] is not None:
            keys(x['upload'], {'metadata', 'ticket', 'ref'})
            require(self.intent['client'] == 'code' and x['upload']['metadata'] == workspace_metadata(self.intent['source']), 'source upload intent changed')
            ticket = x['upload']['ticket']
            if ticket is not None:
                keys(ticket, {'id', 'upload'}, {'version'}); require(isinstance(ticket['id'], str) and COMPONENT.fullmatch(ticket['id']) and type(ticket['upload']) is bool, 'invalid upload ticket')
                if 'version' in ticket: require(type(ticket['version']) is int and ticket['version'] > 0, 'invalid uploaded version')
            if x['upload']['ref'] is not None:
                v = ref(x['upload']['ref'], 'workspace'); require(ticket is not None and ticket.get('version') == v['version'] and v['sha256'] == self.intent['source']['sha256'] and v['id'] == 'initial/project', 'uploaded source ref changed')

    def _inventory(self):
        allowed = set(self.data['files']) | {'run.json', 'intent.json', '.lock', 'run.json.pending'}
        allowed |= {name + '.pending' for name in self.data['files']}
        dirs = {str(p) for name in allowed for p in PurePosixPath(name).parents if str(p) != '.'}
        def walk(fd, prefix=''):
            with os.scandir(fd) as entries:
                for entry in entries:
                    name = prefix + entry.name
                    if name in dirs:
                        child = os.open(entry.name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
                        try: require(stat.S_IMODE(os.fstat(child).st_mode) == 0o700, 'nonprivate output directory'); walk(child, name + '/')
                        finally: os.close(child)
                    else:
                        require(name in allowed and entry.is_file(follow_symlinks=False), 'unknown or conflicting output file')
                        leaf = os.open(entry.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=fd)
                        try:
                            bound = 0 if name == '.lock' else MAX_CONTROL if name in ('intent.json', 'run.json', 'run.json.pending') else self.data['files'][name.removesuffix('.pending')]['size']
                            self._regular(leaf, bound)
                        finally: os.close(leaf)
        walk(self.fd)
        for name, meta in self.data['files'].items():
            try: raw = self._read(name, MAX_FILE)
            except FileNotFoundError:
                require(not any(name in v['files'] for v in self.data['receipts'].values()), 'completed download missing'); continue
            require(len(raw) == meta['size'] and sha(raw) == meta['sha256'], 'existing download conflicts with its saved SHA')

    def save(self):
        if self.disk_sha is not None: require(sha(self._read('run.json', MAX_CONTROL)) == self.disk_sha, 'journal changed while locked')
        self.data['integrity'] = sha(encode({k: v for k, v in self.data.items() if k != 'integrity'})); self._validate()
        raw = encode(self.data); require(len(raw) <= MAX_CONTROL, 'journal exceeds8MiB')
        self._discard('run.json.pending', MAX_CONTROL); self._exclusive('run.json.pending', raw)
        os.replace('run.json.pending', 'run.json', src_dir_fd=self.fd, dst_dir_fd=self.fd); os.fsync(self.fd); self.disk_sha = sha(raw)

    def prepare(self, index, body, parent=None):
        key = str(index); path = '/v1/tasks/' + self.intent['task'] + ('/turns/' + self.intent['turns'][index - 1]['id'] if index else '')
        req = {'method': 'PUT', 'path': path, 'body': encode(body).decode(), 'sha256': sha(encode(body)), 'expected_parent': parent}
        if key in self.data['requests']: require(self.data['requests'][key] == req, 'request identity/body changed')
        else: self.data['requests'][key] = req; self.save()
        return req
    def freeze_record(self, index, value):
        key = str(index); record(value, self.intent, index, self.data['requests'][key]); require(value['state'] in TERMINAL, 'record is not terminal')
        if key in self.data['records']: require(self.data['records'][key] == value, 'original terminal record changed')
        else: self.data['records'][key] = value; self.save()
    def cached(self, name, digest, limit=MAX_FILE):
        meta = self.data['files'].get(name)
        if meta is None: return None
        require(meta['sha256'] == digest and meta['size'] <= limit, 'existing file belongs to a different ref')
        try: raw = self._read(name, limit)
        except FileNotFoundError: return None
        require(sha(raw) == digest and len(raw) == meta['size'], 'existing file checksum changed')
        return raw
    def publish(self, name, raw):
        relative(name); require(isinstance(raw, bytes) and len(raw) <= MAX_FILE, 'download exceeds64MiB')
        meta = {'sha256': sha(raw), 'size': len(raw)}
        if name in self.data['files']: require(self.data['files'][name] == meta, 'refusing to replace conflicting local file')
        else: self.data['files'][name] = meta; self.save()
        try:
            existing = self._read(name, MAX_FILE)
            require(existing == raw, 'refusing to overwrite conflicting local file'); return
        except FileNotFoundError: pass
        temporary = name + '.pending'; self._discard(temporary, MAX_FILE); self._exclusive(temporary, raw)
        parent, leaf = self._parent(name, True)
        try:
            os.link(leaf + '.pending', leaf, src_dir_fd=parent, dst_dir_fd=parent, follow_symlinks=False)
            os.unlink(leaf + '.pending', dir_fd=parent); os.fsync(parent)
        finally: os.close(parent)
        _after_publish(name)
    def finish(self, index, names, cp):
        key = str(index); row = self.data['records'][key]
        value = {'state': row['state'], 'checkpoint': cp, 'files': names, 'record_sha256': sha(encode(row))}
        if key in self.data['receipts']: require(self.data['receipts'][key] == value, 'receipt changed')
        else: self.data['receipts'][key] = value; self.save()
        self._inventory()

def workspace_metadata(source):
    return {'kind': 'workspace', 'id': 'initial/project', 'base_version': 0, 'adapter_version': 'code-http-client.v1', 'runtime_version': 'uploaded',
            'format': 'workspace-tar.v1', 'media_type': 'application/x-tar', 'name': 'initial-source', 'origin': 'saas-http-client',
            'completeness': 'persisted-files', 'sha256': source['sha256'], 'size': source['size']}
