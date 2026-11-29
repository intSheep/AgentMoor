#!/usr/bin/env python3
"""Upload a code workspace and download verified results using public HTTP only."""
import argparse
import importlib.util
import math
import sys
import urllib.error
import hashlib
import io
import json
from pathlib import Path, PurePosixPath
import ssl
import tarfile
import time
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


def sha(raw):
    return hashlib.sha256(raw).hexdigest()


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, request, fp, code, message, headers, newurl):
        return None


class CodeClient:
    def __init__(self, endpoint, token, task_id='code-job', ssl_context=None, upload_token=None, trusted_test_http=False):
        url=urllib.parse.urlsplit(endpoint)
        assert (url.scheme=='https' or trusted_test_http is True and url.scheme=='http' and url.hostname in ('127.0.0.1','localhost','::1')) and url.netloc and not url.username and not url.password and not url.query and not url.fragment
        assert '/' not in task_id and task_id
        assert isinstance(token,str) and token and len(token)<=64<<10 and not any(c.isspace()for c in token),'missing or malformed submit credential'
        assert upload_token is None or isinstance(upload_token,str) and upload_token and len(upload_token)<=64<<10 and not any(c.isspace()for c in upload_token),'malformed upload credential'
        self.endpoint,self.token,self.upload_token=_state.endpoint(endpoint),token,upload_token
        self.route='/v1/tasks/'+task_id
        handlers=[urllib.request.ProxyHandler({}),NoRedirect()]
        if ssl_context is not None:handlers.append(urllib.request.HTTPSHandler(context=ssl_context))
        self.opener=urllib.request.build_opener(*handlers)

    def request(self,method,path,body=None,raw=False,token=None):
        assert isinstance(path,str) and path.startswith('/v1/') and not path.startswith('//')
        data=body if raw or isinstance(body,bytes) else json.dumps(body).encode() if body is not None else None
        call=urllib.request.Request(self.endpoint+path,data=data,method=method,headers={
            'Authorization':'Bearer '+(token or self.token),'Content-Type':'application/octet-stream' if raw else 'application/json'})
        with self.opener.open(call,timeout=10) as response:
            limit=64<<20 if method=='GET' and path.startswith('/v1/content?') else 2<<20
            data=response.read(limit+1)
            assert len(data)<=limit,'response exceeds client bound'
            return data

    def publish_workspace(self,raw,key='initial/project'):
        assert isinstance(raw,bytes) and 0<len(raw)<=64<<20 and self.upload_token
        metadata={'kind':'workspace','id':key,'base_version':0,'adapter_version':'code-http-client.v1','runtime_version':'uploaded',
                  'format':'workspace-tar.v1','media_type':'application/x-tar','name':'initial-source','origin':'saas-http-client',
                  'completeness':'persisted-files','sha256':sha(raw),'size':len(raw)}
        ticket=json.loads(self.request('POST','/v1/changes',metadata,token=self.upload_token));route='/v1/changes/'+ticket['id']
        if ticket.get('upload'):self.request('PUT',route+'/content',raw,raw=True,token=self.upload_token)
        version=json.loads(self.request('POST',route+'/commit',token=self.upload_token))['version']
        return {'kind':'workspace','id':key,'version':version,'sha256':sha(raw),'content_path':'/v1/content?'+urllib.parse.urlencode({'id':key,'kind':'workspace','version':version})}

    def submit(self,spec):
        assert spec['mode']=='code-turn.v1' and spec['initial_workspace']['kind']=='workspace'
        return json.loads(self.request('PUT',self.route,spec))

    def ask(self,session,message,turn=None,expected_parent=None):
        turn=turn or str(uuid.uuid4())
        question={'session_id':session,'message':message}
        if expected_parent is not None:question['expected_parent']=_state.checkpoint(expected_parent)
        row=json.loads(self.request('PUT',self.route+'/turns/'+turn,question))
        assert row['turn_id']==turn and row['parent']['session_id']==session
        return turn

    def wait(self,turn=None,state=None,seconds=900,interval=1):
        route=self.route+('/turns/'+turn if turn else '');deadline=time.monotonic()+seconds
        while time.monotonic()<deadline:
            row=json.loads(self.request('GET',route))
            if row['state'] not in ('queued','running','cancelling'):
                if state is not None:assert row['state']==state,('unexpected terminal state',row['state'],row.get('error'))
                return row
            time.sleep(interval)
        raise TimeoutError('task has not published a terminal result')

    def checkpoint(self):
        return json.loads(self.request('GET',self.route+'/checkpoint'))

    def download(self,ref):
        raw=self.request('GET',ref['content_path']);assert sha(raw)==ref['sha256'],'download checksum mismatch'
        return raw

    def download_result(self,row,directory):
        directory=Path(directory);directory.mkdir(mode=0o700)
        (directory/'record.json').write_text(json.dumps(row,indent=2)+'\n')
        if row['state']=='succeeded':
            prefix='turns/'+row['turn_id']+'/' if row.get('turn_id') else ''
            output=row['spec']['output']
            artifact,=[ref for ref in row['assets'] if ref['kind']=='artifact' and ref['id']==prefix+'out/'+output]
            limits={'changes.patch':8<<20,'tests.json':64<<10,'tests.stdout':1<<20,'tests.stderr':1<<20}
            max_bundle=11<<20
            raw=self.download(artifact);(directory/'delivery.tar').write_bytes(raw)
            for kind in ('workspace','session'):
                ref,=[ref for ref in row['assets'] if ref['kind']==kind]
                (directory/(kind+'.tar')).write_bytes(self.download(ref))
        else:
            ref=row.get('diagnostics')
            if not ref:return {'state':row['state'],'diagnostics':'unavailable','directory':str(directory)}
            prefix='turns/'+row['turn_id']+'/' if row.get('turn_id') else ''
            assert ref['kind']=='artifact' and ref['id']==prefix+'diagnostics/diagnostics.tar'
            raw=self.download(ref);(directory/'diagnostics.tar').write_bytes(raw)
            limits={'receipt.json':64<<10,'check.stdout':1<<20,'check.stderr':1<<20,'native.stdout':2<<20,'native.stderr':64<<10}
            max_bundle=4<<20
        members=set(limits);assert len(raw)<=max_bundle,'delivery archive exceeds its bound'
        sizes={}
        with tarfile.open(fileobj=io.BytesIO(raw),mode='r:') as archive:
            seen=set();total=0
            for index,entry in enumerate(archive):
                assert index<8 and entry.isfile() and entry.name in members and entry.name not in seen,'unexpected delivery member'
                assert str(PurePosixPath(entry.name))==entry.name and 0<=entry.size<=limits[entry.name]
                total+=entry.size;assert total<=max_bundle
                sizes[entry.name]=entry.size
                seen.add(entry.name)
                with (directory/entry.name).open('xb') as stream:stream.write(archive.extractfile(entry).read())
            assert seen==members,'incomplete delivery bundle'
            log_prefix='tests' if row['state']=='succeeded' else 'check'
            assert sizes[log_prefix+'.stdout']+sizes[log_prefix+'.stderr']<=1<<20,'combined check output exceeds its bound'
        return {'state':row['state'],'directory':str(directory)}


def json_request(client, method, path, body=None, upload=False):
    return _state.decode(client.request(method, path, body, token=client.upload_token if upload else None))


def upload_saved(client, journal):
    if journal.data['upload'] is None:
        journal.data['upload'] = {'metadata': _state.workspace_metadata(journal.intent['source']), 'ticket': None, 'ref': None}; journal.save()
    data = journal.data['upload']
    if data['ref'] is not None: return data['ref']
    _state.require(client.upload_token, 'source upload incomplete; supply --upload-token-file to resume')
    _state.require(_state.scope(json_request(client, 'GET', '/v1/context', upload=True)) == journal.intent['scope'], 'upload credential scope differs from saved intent')
    # The metadata bytes and source digest are already durable before Begin.
    ticket = json_request(client, 'POST', '/v1/changes', _state.encode(data['metadata']), upload=True)
    _state.keys(ticket, {'id', 'upload'}, {'version'})
    _state.require(isinstance(ticket['id'], str) and _state.COMPONENT.fullmatch(ticket['id']) and type(ticket['upload']) is bool, 'invalid upload ticket')
    if data['ticket'] is not None: _state.require(data['ticket']['id'] == ticket['id'], 'upload operation identity changed')
    data['ticket'] = ticket; journal.save()
    route = '/v1/changes/' + ticket['id']
    if ticket['upload']:
        raw = journal.cached('source.tar', journal.intent['source']['sha256'])
        _state.require(raw is not None, 'private source snapshot missing')
        client.request('PUT', route + '/content', raw, raw=True, token=client.upload_token)
    committed = json_request(client, 'POST', route + '/commit', upload=True)
    _state.keys(committed, {'id', 'upload', 'version'})
    _state.require(committed['id'] == ticket['id'] and type(committed['upload']) is bool and type(committed['version']) is int and committed['version'] > 0, 'invalid committed upload identity')
    data['ticket'] = committed
    data['ref'] = {'kind': 'workspace', 'id': 'initial/project', 'version': committed['version'], 'sha256': journal.intent['source']['sha256'],
                   'content_path': '/v1/content?' + urllib.parse.urlencode({'id': 'initial/project', 'kind': 'workspace', 'version': committed['version']})}
    journal.save(); return data['ref']


def poll_saved(client, journal, index, request, timeout, interval):
    saved = journal.data['records'].get(str(index))
    if saved is not None:
        _state.record(saved, journal.intent, index, request)
        return saved
    try: row = json_request(client, 'GET', request['path'])
    except urllib.error.HTTPError as error:
        status = error.code; error.close()
        if status != 404: raise
        if index:
            latest = json_request(client, 'GET', client.route + '/checkpoint')
            _state.require(_state.same_checkpoint(latest, request['expected_parent']), 'saved parent is no longer current; request was not resubmitted')
        row = json_request(client, 'PUT', request['path'], request['body'].encode())
    deadline = time.monotonic() + timeout
    while True:
        _state.record(row, journal.intent, index, request)
        if row['state'] in _state.TERMINAL: journal.freeze_record(index, row); return row
        if time.monotonic() >= deadline: raise TimeoutError('poll deadline reached; use --resume with this directory')
        time.sleep(min(interval, max(0, deadline - time.monotonic())))
        row = json_request(client, 'GET', request['path'])


def saved_downloads(client, journal, row, index):
    directory = 'round-' + str(index); names = []
    def publish(name, raw):
        name = directory + '/' + name; journal.publish(name, raw); names.append(name)
    def fetch(name, reference, limit):
        _state.ref(reference)
        raw = journal.cached(directory + '/' + name, reference['sha256'], limit)
        if raw is None: raw = client.download(reference)
        _state.require(len(raw) <= limit and sha(raw) == reference['sha256'], 'download exceeds bound or changed SHA')
        return raw
    publish('record.json', _state.encode(row))
    prefix = 'turns/' + row['turn_id'] + '/' if row.get('turn_id') else ''
    if row['state'] == 'succeeded':
        found = [v for v in row.get('assets', []) if v['kind'] == 'artifact' and v['id'] == prefix + 'out/delivery.tar']
        _state.require(len(found) == 1, 'missing or duplicate delivery artifact')
        raw = fetch('delivery.tar', found[0], 11 << 20); bundle = 'delivery.tar'
        limits = {'changes.patch': 8 << 20, 'tests.json': 64 << 10, 'tests.stdout': 1 << 20, 'tests.stderr': 1 << 20}; max_bundle = 11 << 20
    else:
        reference = row.get('diagnostics')
        if not reference: return names
        _state.require(reference['kind'] == 'artifact' and reference['id'] == prefix + 'diagnostics/diagnostics.tar', 'diagnostic ref is not this failed turn')
        raw = fetch('diagnostics.tar', reference, 4 << 20); bundle = 'diagnostics.tar'
        limits = {'receipt.json': 64 << 10, 'check.stdout': 1 << 20, 'check.stderr': 1 << 20, 'native.stdout': 2 << 20, 'native.stderr': 64 << 10}; max_bundle = 4 << 20
    slots = {}; total = 0
    with tarfile.open(fileobj=io.BytesIO(raw), mode='r:') as archive:
        for count, member in enumerate(archive):
            _state.require(count < 8 and member.isfile() and member.name in limits and member.name not in slots and not member.pax_headers
                           and 0 <= member.size <= limits[member.name], 'unexpected delivery member')
            total += member.size; _state.require(total <= max_bundle, 'delivery exceeds bundle bound')
            slots[member.name] = archive.extractfile(member).read()
            _state.require(len(slots[member.name]) == member.size, 'short delivery member')
    _state.require(slots.keys() == limits.keys(), 'incomplete delivery bundle')
    logs = 'tests' if row['state'] == 'succeeded' else 'check'
    _state.require(len(slots[logs + '.stdout']) + len(slots[logs + '.stderr']) <= 1 << 20, 'combined check output exceeds bound')
    publish(bundle, raw)
    if row['state'] == 'succeeded':
        for kind in ('workspace', 'session'):
            refs = [v for v in row['assets'] if v['kind'] == kind]; _state.require(len(refs) == 1, 'duplicate or missing checkpoint asset')
            publish(kind + '.tar', fetch(kind + '.tar', refs[0], 64 << 20))
    for name, value in slots.items(): publish(name, value)
    return names


def run(args):
    _state.require(all(math.isfinite(x) and x > 0 for x in (args.timeout, args.interval)), 'timeout/interval must be positive')
    token = _state.credential(args.token_file); upload = _state.credential(args.upload_token_file) if args.upload_token_file else None
    context = ssl.create_default_context(cafile=args.ca)
    if args.resume:
        journal = _state.State(args.resume, 'code')
    else:
        _state.require(args.endpoint and args.source_tar and args.instruction and upload, 'new code run requires endpoint, source, instruction and upload credential')
        client = CodeClient(_state.endpoint(args.endpoint), token, args.task or 'code-job', context, upload)
        current = _state.scope(json_request(client, 'GET', '/v1/context')); source = _state.read_external(args.source_tar)
        _state.require(source, 'empty source archive')
        spec = {'mode': 'code-turn.v1', 'instruction': args.instruction, 'input': args.input or '', 'output': 'delivery.tar'}
        intent = {'schema': 'agentmoor.client-intent.v1', 'client': 'code', 'endpoint': client.endpoint, 'task': args.task or 'code-job', 'scope': current,
                  'spec': spec, 'turns': [{'id': str(uuid.uuid4()), 'message': message} for message in args.follow_up or []], 'source': {'sha256': sha(source), 'size': len(source)}}
        journal = _state.State(args.output_dir, 'code', intent)
        try: journal.publish('source.tar', source)
        except BaseException: journal.close(); raise
    with journal:
        intent = journal.intent
        for actual, saved, name in ((args.endpoint, intent['endpoint'], 'endpoint'), (args.task, intent['task'], 'task'), (args.instruction, intent['spec']['instruction'], 'instruction'), (args.input, intent['spec']['input'], 'input')):
            if actual is not None: _state.require((_state.endpoint(actual) if name == 'endpoint' else actual) == saved, name + ' differs from saved intent')
        if args.follow_up is not None: _state.require(args.follow_up == [v['message'] for v in intent['turns']], 'followups differ from saved intent')
        if args.source_tar:
            original = _state.read_external(args.source_tar); _state.require({'sha256': sha(original), 'size': len(original)} == intent['source'], 'source differs from saved intent')
        client = CodeClient(intent['endpoint'], token, intent['task'], context, upload)
        _state.require(_state.scope(json_request(client, 'GET', '/v1/context')) == intent['scope'], 'credential scope differs from saved intent')
        reference = upload_saved(client, journal)
        for index in range(1 + len(intent['turns'])):
            parent = journal.data['receipts'][str(index - 1)]['checkpoint'] if index else None
            body = {'session_id': parent['session_id'], 'message': intent['turns'][index - 1]['message'], 'expected_parent': parent} if index else {**intent['spec'], 'initial_workspace': reference}
            request = journal.prepare(index, body, parent)
            row = poll_saved(client, journal, index, request, args.timeout, args.interval)
            cp = _state.record_checkpoint(row, intent, index, request) if row['state'] == 'succeeded' else None
            names = saved_downloads(client, journal, row, index); journal.finish(index, names, cp)
            summary = {'state': row['state'], 'directory': str(journal.path / ('round-' + str(index)))}
            if row['state'] != 'succeeded': summary['diagnostics'] = 'downloaded' if row.get('diagnostics') else 'unavailable'
            print(json.dumps(summary, sort_keys=True), flush=True)
            if row['state'] != 'succeeded': return 2
    return 0


def main():
    parser = argparse.ArgumentParser(__doc__)
    parser.add_argument('--endpoint'); parser.add_argument('--token-file', required=True, help='Submit + Read token')
    parser.add_argument('--upload-token-file', help='required only for an unfinished initial upload')
    parser.add_argument('--ca'); parser.add_argument('--task'); parser.add_argument('--source-tar'); parser.add_argument('--instruction'); parser.add_argument('--input')
    parser.add_argument('--follow-up', action='append', default=None)
    group = parser.add_mutually_exclusive_group(required=True); group.add_argument('--output-dir'); group.add_argument('--resume')
    parser.add_argument('--timeout', type=float, default=900); parser.add_argument('--interval', type=float, default=1)
    args = parser.parse_args()
    try: return run(args)
    except (AssertionError, _state.StateError, OSError, urllib.error.URLError, ValueError, KeyError, TypeError, tarfile.TarError) as error:
        message = 'HTTP ' + str(error.code) if isinstance(error, urllib.error.HTTPError) else 'transport failed; use --resume with the saved directory' if isinstance(error, urllib.error.URLError) else str(error)
        print('code-task: ' + message, file=sys.stderr); return 1


if __name__ == '__main__': raise SystemExit(main())
