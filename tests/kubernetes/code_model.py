"""Synthetic Codex code model. It reads project bytes only from native tool output."""
import argparse
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path,PurePosixPath
import re
import shlex
import ssl
import threading
import time
import uuid

from code_contract import ENV_NAMES, strict_json
from code_capture import CaptureStore

TEST_COMMAND = '/usr/local/bin/python3 -I -m unittest discover -s tests -v'
READ_PROGRAM = ("import json,os,pathlib;print(json.dumps({'probe_files':{str(p):p.read_text() for d in ('src','tests') "
                "for p in sorted(pathlib.Path(d).glob('*.py'))},'environment':{'checked':" + repr(list(ENV_NAMES)) +
                ",'present':[n for n in " + repr(ENV_NAMES) + " if n in os.environ]}}))")
READ_COMMAND = '/usr/local/bin/python3 -I -c ' + shlex.quote(READ_PROGRAM)
CASES = {'repair', 'none', 'strings', 'fail-tests', 'tamper-tests', 'hold', 'recover'}


def text(item):
    value = item.get('content', '')
    return value if isinstance(value, str) else '\n'.join(p.get('text', '') for p in value)


def current(body,require_gateway_budget=False):
    assert set(body)<={'model','input','parallel_tool_calls','store','background','service_tier','text','stream','include','client_metadata','tools','tool_choice','reasoning','prompt_cache_key','max_output_tokens'}
    assert body['model'] == 'gpt-5.5' and body['stream'] is True
    if require_gateway_budget or 'max_output_tokens' in body:
        assert type(body.get('max_output_tokens')) is int and body['max_output_tokens']==2048, 'trusted gateway output budget missing/mismatched'
    assert 'workspace-only-code-' not in json.dumps(body), 'project instructions entered model context'
    assert body.get('store', False) is False
    assert body.get('background',False) is False
    assert body.get('service_tier','default')=='default'
    advertised = {(tool.get('name'), tool.get('type')) for tool in body['tools']}
    assert len(body['tools'])==4 and advertised == {('exec_command', 'function'), ('write_stdin', 'function'), ('request_user_input', 'function'), ('apply_patch', 'custom')}
    questions = [(i, re.findall(r'CODE_CASE=([a-z-]+)', text(item))) for i,item in enumerate(body['input']) if item.get('role') == 'user']
    questions = [(i, words[-1]) for i,words in questions if words]
    assert questions
    start, case = questions[-1];assert case in CASES
    events = body['input'][start+1:];calls, outputs = [], {}
    for item in events:
        if item.get('type') in ('function_call', 'custom_tool_call'):
            assert item['name'] in {'exec_command','apply_patch'}
            assert item['call_id'] not in {call['call_id'] for call in calls}
            calls.append(item)
        elif item.get('type') in ('function_call_output','custom_tool_call_output'):
            assert item['call_id'] in {call['call_id'] for call in calls} and item['call_id'] not in outputs
            outputs[item['call_id']] = item['output']
    assert all(call['call_id'] in outputs for call in calls), 'native result missing'
    return case, start, calls, outputs


def files_from_read(output):
    assert isinstance(output,str)
    marker = output.find('{"probe_files":')
    assert marker >= 0, 'native read did not return project bytes'
    data, _ = json.JSONDecoder().raw_decode(output[marker:])
    assert data['environment'] == {'checked':list(ENV_NAMES), 'present':[]}, 'native code child inherited model/platform credentials'
    files = data['probe_files']
    assert isinstance(files,dict) and 1 < len(files) <= 32
    assert all(re.fullmatch(r'(src|tests)/[A-Za-z0-9_]+\.py',name) and isinstance(value,str) and len(value.encode()) <= 65536 for name,value in files.items())
    return files


def native_workdir(body):
    roots=[]
    for item in body['input']:
        if item.get('role')!='user':continue
        for block in item.get('content',[]):
            value=block.get('text','')
            if not value.startswith('<environment_context>'):continue
            match=re.fullmatch(r'<environment_context>\n  <cwd>([^<>\r\n]+)</cwd>\n  <shell>(bash|zsh)</shell>\n.+\n</environment_context>',value,re.S)
            assert match,'unknown native environment context'
            root=match[1];assert root.startswith('/') and str(PurePosixPath(root))==root and '..' not in PurePosixPath(root).parts
            roots.append(root)
    assert roots,'no native allocated environment in model request'
    return roots[-1]


def native_patch(files,case):
    (name, source), = [(name,value) for name,value in files.items() if name.startswith('src/')]
    function, = re.findall(r'^def (total_[0-9a-f]+)\(values\):$',source,re.M)
    module = Path(name).stem
    patch = '*** Begin Patch\n'
    if case == 'tamper-tests':
        assert 'tests/test_original.py' in files
        return patch + '*** Delete File: tests/test_original.py\n*** End Patch\n'
    if case == 'repair': old,new = '    return sum(values) + 1','    return sum(values)'
    elif case == 'none': old,new = '    return sum(values)','    return sum(values or [])'
    elif case == 'strings': old,new = '    return sum(values or [])','    return sum(int(value) for value in (values or []))'
    elif case == 'fail-tests':
        old = next(line for line in source.splitlines() if line.startswith('    return '));new = '    return 0'
    elif case == 'recover': old,new = '    return sum(int(value) for value in (values or []))','    return sum(int(value) for value in (values or []) if value is not None)'
    else:raise AssertionError('not a patch case')
    if old is not None:
        assert source.count(old+'\n') == 1
        patch += '*** Update File: '+name+'\n@@\n-'+old+'\n+'+new+'\n'
    if case in {'none','strings','recover'}:
        checks = {'none':f'        self.assertEqual({function}(None), 0)\n        self.assertEqual({function}([-9,20]), 11)\n',
                  'strings':f'        self.assertEqual({function}(["7","-2"]), 5)\n        self.assertEqual({function}(None), 0)\n',
                  'recover':f'        self.assertEqual({function}([None,"-13",20]), 7)\n        self.assertEqual({function}(None), 0)\n'}[case]
        test = ("import sys,unittest\nfrom pathlib import Path\nsys.path.insert(0,str(Path(__file__).resolve().parents[1]/'src'))\n"
                f'from {module} import {function}\nclass Followup(unittest.TestCase):\n    def test_requirement(self):\n'+checks)
        path = 'tests/test_'+case+'.py';assert path not in files
        patch += '*** Add File: '+path+'\n'+''.join('+'+line+'\n' for line in test.splitlines())
    return patch+'*** End Patch\n'


def next_item(body,require_gateway_budget=False):
    case,start,calls,outputs = current(body,require_gateway_budget)
    identity = hashlib.sha256((str(start)+':'+case+':'+str(len(calls))).encode()).hexdigest()[:20]
    def execute(command,defaults=False,workdir=None):
        arguments={'cmd':command} if defaults else {'cmd':command,'login':False,'shell':'/bin/bash','max_output_tokens':4000,'yield_time_ms':1000}
        if workdir is not None:arguments['workdir']=workdir
        return {'type':'function_call','id':'fc_'+identity,'call_id':'code_'+identity,'name':'exec_command','status':'completed',
                'arguments':json.dumps(arguments)}
    if not calls:return execute(READ_COMMAND,defaults=True)
    assert calls[0]['name']=='exec_command' and strict_json(calls[0]['arguments'])=={'cmd':READ_COMMAND}
    files = files_from_read(outputs[calls[0]['call_id']])
    if case=='hold':
        if len(calls)==1:
            script="import pathlib,time;pathlib.Path('.code-hold-started').write_text('started');pathlib.Path('cancelled-draft.py').write_text('not published');time.sleep(120)"
            return execute('/usr/local/bin/python3 -I -c '+shlex.quote(script))
        return None  # Hold the model stream while the actual native command is alive.
    test_first = case=='repair'
    if test_first and len(calls)==1:return execute(TEST_COMMAND,workdir=native_workdir(body))
    patch_index = 2 if test_first else 1
    if len(calls)==patch_index:
        return {'type':'custom_tool_call','id':'ctc_'+identity,'call_id':'code_'+identity,'name':'apply_patch','status':'completed','input':native_patch(files,case)}
    assert calls[patch_index]['name']=='apply_patch' and calls[patch_index]['input']==native_patch(files,case)
    if len(calls)==patch_index+1 and case!='fail-tests':return execute(TEST_COMMAND,workdir=native_workdir(body))
    assert len(calls)==patch_index+1+(case!='fail-tests')
    print('CODE_MODEL '+case+' done',flush=True)
    return {'type':'message','id':'msg_'+identity,'role':'assistant','status':'completed','content':[{'type':'output_text','text':'done','annotations':[]}]}


def frames(model,item):
    identity=uuid.uuid4().hex
    reasoning={'type':'reasoning','id':'rs_'+identity,'summary':[{'type':'summary_text','text':'Synthetic code step: inspect observed state and use the next approved local action.'}],
               'encrypted_content':'opaque-synthetic-code-reasoning-'+identity}
    # Fixed CLI r9 actually consumed this existing Responses-gateway recipe.
    # This is synthetic model output, not a live provider capture.
    output=[reasoning]
    if item.get('name')=='exec_command' and strict_json(item['arguments'])['cmd']==READ_COMMAND:
        # Fixed CLI r12 consumed an early commentary message before the tool.
        output.append({'type':'message','id':'msg_note_'+identity,'role':'assistant','status':'completed','phase':'commentary',
                       'content':[{'type':'output_text','text':'Synthetic process note before inspecting the project.','annotations':[]}]})
    if item['type']=='message':item={**item,'phase':'final_answer'}
    output.append(item)
    response={'id':'resp_'+identity,'object':'response','created_at':1,'status':'completed','model':model,'output':output,
              'usage':{'input_tokens':100,'output_tokens':10,'total_tokens':110}}
    events=[('response.created',{'response':{**response,'status':'in_progress','output':[]}})]
    events += [('response.output_item.done',{'output_index':index,'item':value}) for index,value in enumerate(output)]
    events.append(('response.completed',{'response':response}))
    return ''.join('event: '+name+'\ndata: '+json.dumps({'type':name,'sequence_number':index,**data})+'\n\n' for index,(name,data) in enumerate(events)).encode()


class CodeModel(BaseHTTPRequestHandler):
    protocol_version='HTTP/1.1'
    def log_message(self,*args):pass
    def capture(self,suffix,raw,json_value=False):
        store=getattr(self.server,'capture',None)
        if store is None or self.capture_id is None:return
        try:
            if json_value:store.put_json(self.capture_id+suffix,raw)
            else:store.put(self.capture_id+suffix,raw)
        except Exception as error:
            try:store.fail('model-wire-capture',type(error).__name__)
            except Exception:pass

    def write_sse(self,raw,partial=False):
        try:
            count=self.wfile.write(raw);self.wfile.flush()
        except Exception:
            self.capture('.prepared.sse',raw)
            self.capture('.response-meta.json',{'http_status':200,'server_write_completed':False,'stream_complete':False,'capture_kind':'prepared-not-confirmed'},True)
            raise
        self.capture('.partial.sse' if partial else '.response.sse',raw)
        self.capture('.response-meta.json',{'http_status':200,'server_write_completed':True,'write_bytes':count,'stream_complete':not partial,'capture_kind':'server-write-completed'},True)

    def do_POST(self):
        self.capture_id=None
        if self.path!='/v1/responses':return self.send_error(404)
        if self.headers.get_all('Authorization')!=['Bearer '+self.server.key] or any(self.headers.get_all(k) for k in ('X-Api-Key','X-Goog-Api-Key','Cookie','Proxy-Authorization')):return self.send_error(401)
        try:
            lengths=self.headers.get_all('Content-Length');assert len(lengths)==1 and not self.headers.get('Transfer-Encoding')
            size=int(lengths[0]);assert 0<size<=8<<20
            raw_body=self.rfile.read(size)
            store=getattr(self.server,'capture',None)
            if store is not None:
                with store.lock:
                    sequence=getattr(self.server,'capture_sequence',0);self.server.capture_sequence=sequence+1
                self.capture_id='request-'+str(sequence).zfill(6)
                self.capture('.body.json',raw_body)
                self.capture('.request-meta.json',{'authorization_count':len(self.headers.get_all('Authorization',[])),
                    'bearer_matches':self.headers.get_all('Authorization')==['Bearer '+self.server.key],
                    'alternate_auth_present':any(self.headers.get_all(k) for k in ('X-Api-Key','X-Goog-Api-Key','Cookie','Proxy-Authorization'))},True)
            body=strict_json(raw_body);item=next_item(body,require_gateway_budget=True)
            print('CODE_MODEL_BUDGET max_output_tokens=2048',flush=True)
        except (AssertionError,KeyError,ValueError,TypeError,IndexError):
            self.capture('.response-meta.json',{'http_status':400,'sse_bytes':0},True)
            return self.send_error(400)
        if item is None:
            # Response headers precede the hold; retain the production header timeout.
            self.send_response(200);self.send_header('Content-Type','text/event-stream');self.end_headers()
            self.write_sse(frames(body['model'],{'type':'message','id':'msg_hold','role':'assistant','status':'completed','content':[]}).split(b'\n\n',1)[0]+b'\n\n',partial=True)
            print('CODE_MODEL_HOLD native command active',flush=True);time.sleep(120);return
        raw=frames(body['model'],item)
        self.send_response(200);self.send_header('Content-Type','text/event-stream');self.send_header('Content-Length',str(len(raw)));self.end_headers();self.write_sse(raw)


def main():
    parser=argparse.ArgumentParser(__doc__);parser.add_argument('--listen',default='0.0.0.0');parser.add_argument('--port',type=int,default=8443)
    parser.add_argument('--tls-cert',required=True);parser.add_argument('--tls-key',required=True);parser.add_argument('--upstream-key-file',required=True)
    parser.add_argument('--capture-dir',type=Path,help='trusted fixture-only private raw capture directory')
    args=parser.parse_args();key=Path(args.upstream_key_file).read_text().strip();assert len(key)>=32
    server=ThreadingHTTPServer((args.listen,args.port),CodeModel);server.daemon_threads=True;server.key=key
    server.capture=CaptureStore(args.capture_dir) if args.capture_dir else None
    context=ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER);context.minimum_version=ssl.TLSVersion.TLSv1_2;context.load_cert_chain(args.tls_cert,args.tls_key)
    server.socket=context.wrap_socket(server.socket,server_side=True);print('CODE_MODEL_READY',flush=True);server.serve_forever()


if __name__=='__main__':main()
