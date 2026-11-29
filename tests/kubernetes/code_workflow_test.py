"""Offline code acceptance controls. Project files are data, never executed here."""
import copy
from http.server import BaseHTTPRequestHandler,ThreadingHTTPServer
import importlib.util
import io
import json
from pathlib import Path
import secrets
import sys
import tarfile
import tempfile
import threading
import time
import unittest
from unittest import mock
import urllib.error
import urllib.parse
import uuid

sys.path.insert(0,str(Path(__file__).resolve().parents[1]))
from code_contract import CodeClient,ENV_NAMES,CHECK_ARGV,archive,canonical,check_receipt,manifest,pack,project,sha,strict_json,synthetic_project,_public
from code_model import READ_COMMAND,TEST_COMMAND,current,files_from_read,frames,native_patch,next_item,CodeModel
from code_oracle import replay,verify_data
from codex_code_journal import validate


def standard_patch(before,after):
    result=''
    for name in sorted(set(before)|set(after)):
        if before.get(name)==after.get(name):continue
        old=before.get(name,b'').decode().splitlines(keepends=True);new=after.get(name,b'').decode().splitlines(keepends=True)
        result+='diff --git a/'+name+' b/'+name+'\n'
        if name not in before:result+='new file mode 100600\n'
        result+='--- '+('a/'+name if name in before else '/dev/null')+'\n+++ b/'+name+'\n'
        result+=f'@@ -{1 if old else 0},{len(old)} +{1 if new else 0},{len(new)} @@\n'
        result+=''.join('-'+line for line in old)+''.join('+'+line for line in new)
    return result.encode()


def native_environment(cwd='/synthetic/work',shell='bash'):
    filesystem='<filesystem><workspace_roots><root>'+cwd+'</root></workspace_roots><permission_profile type="disabled"><file_system type="unrestricted" /></permission_profile></filesystem>'
    world={'environments':{'local':{'cwd':cwd,'status':'available','shell':shell}},'current_date':'2026-11-30','timezone':'UTC','filesystem':filesystem}
    context='<environment_context>\n  <cwd>'+cwd+'</cwd>\n  <shell>'+shell+'</shell>\n  <current_date>2026-11-30</current_date>\n  <timezone>UTC</timezone>\n  '+filesystem+'\n</environment_context>'
    return world,{'type':'message','role':'user','content':[{'type':'input_text','text':context}]}


def native_fixture():
    session,turn=str(uuid.UUID(int=1)),str(uuid.UUID(int=2));cwd='/synthetic/work';rows=[]
    def emit(kind,payload):rows.append({'timestamp':'2026-11-30T00:00:00Z','type':kind,'payload':payload})
    emit('session_meta',{'id':session,'cli_version':'0.171.0-alpha.13','cwd':cwd})
    emit('event_msg',{'type':'task_started','turn_id':turn,'root_turn_id':turn})
    world,context=native_environment(cwd)
    emit('response_item',context)
    emit('world_state',{'full':True,'state':{'model':'gpt-5.5','environments':world}})
    emit('turn_context',{'turn_id':turn,'root_turn_id':turn,'cwd':cwd,'model':'gpt-5.5'})
    emit('event_msg',{'type':'item_completed','thread_id':session,'turn_id':turn,'item':{'type':'UserMessage','id':'user_0','content':[]}})
    for index,(kind,code,body) in enumerate([('exec',0,'synthetic read\n'),('exec',1,'FAILED original test\n'),('patch',0,'Success. Updated the following files:\nM src/unit.py\n'),('exec',0,'OK\n')]):
        call='call_'+str(index);meta={'turn_id':turn}
        if kind=='exec':
            cmd='read synthetic files' if index==0 else TEST_COMMAND
            emit('response_item',{'type':'function_call','name':'exec_command','call_id':call,'arguments':json.dumps({'cmd':cmd,'login':False,'shell':'/bin/bash'}),'internal_chat_message_metadata_passthrough':meta})
            item={'type':'CommandExecution','id':call,'command':['/bin/bash','-c',cmd],'cwd':'file://'+cwd,'exit_code':code,'status':'completed' if code==0 else 'failed','aggregated_output':body}
            output=f'Chunk ID: synthetic\nWall time: 0 seconds\nProcess exited with code {code}\nOriginal token count: 1\nOutput:\n'+body
        else:
            emit('response_item',{'type':'custom_tool_call','name':'apply_patch','call_id':call,'input':'*** Begin Patch\n*** Update File: src/unit.py\n@@\n-old\n+new\n*** End Patch\n','internal_chat_message_metadata_passthrough':meta})
            item={'type':'FileChange','id':call,'status':'completed','stdout':body,'stderr':'','changes':{cwd+'/src/unit.py':{'type':'update','move_path':None}}}
            output='Exit code: 0\nWall time: 0 seconds\nOutput:\n'+body
        emit('event_msg',{'type':'item_completed','thread_id':session,'turn_id':turn,'item':item})
        emit('response_item',{'type':'function_call_output' if kind=='exec' else 'custom_tool_call_output','call_id':call,'output':output,'internal_chat_message_metadata_passthrough':meta})
    emit('event_msg',{'type':'item_completed','thread_id':session,'turn_id':turn,'item':{'type':'AgentMessage','id':'msg_final','content':[{'type':'Text','text':'done'}]}})
    emit('response_item',{'type':'message','id':'msg_final','role':'assistant','content':[{'type':'output_text','text':'done'}]})
    emit('event_msg',{'type':'task_complete','turn_id':turn,'root_turn_id':turn,'last_agent_message':'done'})
    return session,rows


def encode(rows):return b''.join(canonical(row) for row in rows)


class CodeOffline(unittest.TestCase):
    def test_patch_replays_exact_parent_and_preserves_frozen_tests(self):
        before=synthetic_project();modes={n:0o600 for n in before};after=dict(before)
        source=next(n for n in before if n.startswith('src/'));after[source]=before[source].replace(b'sum(values) + 1',b'sum(values)')
        patch=standard_patch(before,after)
        self.assertEqual(replay(before,modes,patch),(after,modes))
        slots={'changes.patch':patch,'tests.json':b'{}','tests.stdout':b'','tests.stderr':b''}
        verify_data(pack(before),pack(after),pack(slots))
        for changed in (patch.replace(b'a/src/',b'a/../src/',1),patch.replace(b'-    return sum(values) + 1',b'-    return sum(values) + 2'),patch[:-1]):
            with self.subTest(patch=sha(changed)),self.assertRaises(AssertionError):replay(before,modes,changed)
        after['tests/test_original.py']=b'# removed real tests\n'
        slots['changes.patch']=standard_patch(before,after)
        with self.assertRaises(AssertionError):verify_data(pack(before),pack(after),pack(slots))

    def test_archive_paths_duplicates_links_and_complete_slots_fail_closed(self):
        for name in ('../secret','/absolute','a/../b'):
            with self.subTest(name=name),self.assertRaises(AssertionError):archive(pack({name:b'data'}))
        output=io.BytesIO()
        with tarfile.open(fileobj=output,mode='w') as tar:
            item=tarfile.TarInfo('link');item.type=tarfile.SYMTYPE;item.linkname='/outside';tar.addfile(item)
        with self.assertRaises(AssertionError):archive(output.getvalue())
        for raw in (b'{"x":1,"x":2}',b'{"x":1e309}',b'{"x":NaN}'):
            with self.assertRaises(AssertionError):strict_json(raw)

    def test_original_native_results_and_current_call_identity_are_required(self):
        session,rows=native_fixture();proof=validate(encode(rows),session)
        self.assertEqual([a['exit_code'] for a in proof['actions']],[0,1,0,0])
        receipt={'session_id':session,'turn_id':proof['turn_id'],'native_journal_sha256':sha(encode(rows)),'native':{'exit_code':0,'actions':proof['actions']}}
        validate(encode(rows),session,receipt)
        for failure in ('tool error','missing result','foreign turn','unknown tool','outside patch','wrong command','fake output','missing terminal','duplicate call','mutated prefix'):
            changed=copy.deepcopy(rows)
            calls=[r['payload'] for r in changed if r['type']=='response_item' and r['payload']['type'] in ('function_call','custom_tool_call')]
            if failure=='tool error':next(r['payload'] for r in changed if r['payload'].get('type')=='custom_tool_call_output')['output']='Exit code: 1\nOutput:\nerror'
            elif failure=='missing result':changed.remove(next(r for r in changed if r['payload'].get('type')=='custom_tool_call_output'))
            elif failure=='foreign turn':calls[0]['internal_chat_message_metadata_passthrough']['turn_id']=str(uuid.UUID(int=99))
            elif failure=='unknown tool':calls[0]['name']='unapproved_remote_tool'
            elif failure=='outside patch':next(r['payload']['item'] for r in changed if r['payload'].get('item',{}).get('type')=='FileChange')['changes']={'/outside/test.py':{'type':'update','move_path':None}}
            elif failure=='wrong command':next(r['payload']['item'] for r in changed if r['payload'].get('item',{}).get('type')=='CommandExecution')['command']=['/bin/bash','-c','forged']
            elif failure=='fake output':next(r['payload'] for r in changed if r['payload'].get('type')=='function_call_output')['output']='Process exited with code 0\nOutput:\nforged'
            elif failure=='missing terminal':changed.pop()
            elif failure=='duplicate call':calls[-1]['call_id']=calls[0]['call_id']
            else:changed[0]['payload']['cwd']='/rewritten'
            with self.subTest(failure=failure),self.assertRaises((AssertionError,ValueError)):
                validate(encode(changed),session,previous=encode(rows) if failure=='mutated prefix' else b'')
        with self.assertRaises(AssertionError):validate(encode(rows)[:-1],session)
        forged=copy.deepcopy(receipt);forged['native']['actions'][0]['output']['sha256']='0'*64
        with self.assertRaises(AssertionError):validate(encode(rows),session,forged)

    def test_agent_message_projection_cannot_jump_before_tools_but_commentary_can(self):
        session,rows=native_fixture();turn=rows[1]['payload']['turn_id']
        final=next(row for row in rows if row['payload'].get('item',{}).get('type')=='AgentMessage')
        early=copy.deepcopy(rows);projected=next(row for row in early if row['payload'].get('item',{}).get('type')=='AgentMessage');early.remove(projected)
        start=next(index for index,row in enumerate(early) if row['payload'].get('type')=='function_call');early.insert(start,projected)
        with self.assertRaises(AssertionError):validate(encode(early),session)
        commentary=[{'type':'event_msg','payload':{'type':'item_completed','thread_id':session,'turn_id':turn,
                      'item':{'type':'AgentMessage','id':'msg_note','phase':'commentary','content':[{'type':'Text','text':'Inspect the real files first.'}]}}},
                    {'type':'response_item','payload':{'type':'message','id':'msg_note','role':'assistant','phase':'commentary',
                      'content':[{'type':'output_text','text':'Inspect the real files first.','annotations':[]}]}}]
        valid=copy.deepcopy(rows);valid[start:start]=commentary
        for row in valid:
            if row['payload'].get('item',{}).get('id')=='msg_final':row['payload']['item']['phase']='final_answer'
            if row['payload'].get('id')=='msg_final':row['payload']['phase']='final_answer'
        proof=validate(encode(valid),session)
        self.assertEqual([m['phase'] for m in proof['turns'][-1]['messages']],['commentary','final_answer'])
        for failure in ('unknown phase','mismatched phase','mismatched id','mismatched text','final before tools','unpaired commentary'):
            changed=copy.deepcopy(valid)
            event=next(row['payload']['item'] for row in changed if row['payload'].get('item',{}).get('id')=='msg_note')
            response=next(row['payload'] for row in changed if row['payload'].get('id')=='msg_note')
            if failure=='unknown phase':event['phase']=response['phase']='unverified_phase'
            elif failure=='mismatched phase':response['phase']='final_answer'
            elif failure=='mismatched id':response['id']='msg_foreign'
            elif failure=='mismatched text':response['content'][0]['text']='forged summary'
            elif failure=='final before tools':event['phase']=response['phase']='final_answer'
            else:changed.remove(next(row for row in changed if row['payload'] is response))
            with self.subTest(failure=failure),self.assertRaises(AssertionError):validate(encode(changed),session)

    def test_default_exec_uses_verified_world_shell_login_and_exact_root(self):
        valid=None
        for shell in ('bash','zsh'):
            session,rows=native_fixture()
            world=next(r['payload']['state'] for r in rows if r['type']=='world_state')
            world['environments']['environments']['local']['shell']=shell
            next(r['payload']['content'][0] for r in rows if r['type']=='response_item' and r['payload'].get('role')=='user')['text']=native_environment(shell=shell)[1]['content'][0]['text']
            call=next(r['payload'] for r in rows if r['payload'].get('type')=='function_call');command=strict_json(call['arguments'])['cmd'];call['arguments']=json.dumps({'cmd':command})
            item=next(r['payload']['item'] for r in rows if r['payload'].get('item',{}).get('type')=='CommandExecution');item['command']=['/bin/'+shell,'-lc',command]
            second=[r['payload'] for r in rows if r['payload'].get('type')=='function_call'][1]
            second['arguments']=json.dumps({**strict_json(second['arguments']),'workdir':'/synthetic/work'})
            self.assertEqual(validate(encode(rows),session)['actions'][0]['argv'],['/bin/'+shell,'-lc',command])
            self.assertEqual(strict_json(call['arguments']),{'cmd':command})
            valid=rows
        for failure in ('unknown world shell','wrong world cwd','missing world','missing original environment','unknown argument','foreign cwd','relative cwd','subdirectory cwd','explicit unknown shell','wrong argv shell','null login','numeric login','bool tokens','zero tokens','large tokens','bool yield','large yield','async'):
            changed=copy.deepcopy(valid);call=next(r['payload'] for r in changed if r['payload'].get('type')=='function_call');args=strict_json(call['arguments'])
            world=next(r['payload']['state'] for r in changed if r['type']=='world_state')
            if failure=='unknown world shell':world['environments']['environments']['local']['shell']='fish'
            elif failure=='wrong world cwd':world['environments']['environments']['local']['cwd']='/foreign'
            elif failure=='missing world':changed.remove(next(r for r in changed if r['type']=='world_state'))
            elif failure=='missing original environment':changed.remove(next(r for r in changed if r['type']=='response_item' and r['payload'].get('role')=='user'))
            elif failure=='wrong argv shell':next(r['payload']['item'] for r in changed if r['payload'].get('item',{}).get('type')=='CommandExecution')['command'][0]='/bin/bash'
            elif failure=='async':next(r['payload'] for r in changed if r['payload'].get('type')=='function_call_output')['output']='Process running with session ID synthetic\nOutput:\n'
            else:
                field,value={'unknown argument':('remote',True),'foreign cwd':('workdir','/foreign'),'relative cwd':('workdir','.'),'subdirectory cwd':('workdir','/synthetic/work/src'),
                    'explicit unknown shell':('shell','/bin/zsh'),'null login':('login',None),'numeric login':('login',0),'bool tokens':('max_output_tokens',True),
                    'zero tokens':('max_output_tokens',0),'large tokens':('max_output_tokens',8193),'bool yield':('yield_time_ms',True),'large yield':('yield_time_ms',10001)}[failure]
                args[field]=value;call['arguments']=json.dumps(args)
            with self.subTest(failure=failure),self.assertRaises((AssertionError,KeyError)):validate(encode(changed),session)

    def test_model_uses_current_native_read_and_does_not_read_server_project(self):
        files=synthetic_project();source=next(n for n in files if n.startswith('src/'))
        tools=[{'type':'function','name':name} for name in ('exec_command','write_stdin','request_user_input')]+[{'type':'custom','name':'apply_patch'}]
        _,context=native_environment()
        body={'model':'gpt-5.5','stream':True,'store':False,'tools':tools,'input':[context,{'type':'message','role':'user','content':[{'type':'input_text','text':'CODE_CASE=repair preserve tests'}]}]}
        call=next_item(body);self.assertEqual(strict_json(call['arguments']),{'cmd':READ_COMMAND})
        body['input']+=[call,{'type':'function_call_output','call_id':call['call_id'],'output':'Process exited with code 0\nOutput:\n'+json.dumps({'probe_files':{n:r.decode() for n,r in files.items() if n.startswith(('src/','tests/'))},'environment':{'checked':list(ENV_NAMES),'present':[]}})}]
        first_test=next_item(body);self.assertEqual(strict_json(first_test['arguments'])['cmd'],TEST_COMMAND)
        self.assertEqual(strict_json(first_test['arguments'])['workdir'],'/synthetic/work')
        body['input']+=[first_test,{'type':'function_call_output','call_id':first_test['call_id'],'output':'Process exited with code 1\nOutput:\nFAILED'}]
        patch=next_item(body);self.assertEqual(patch['type'],'custom_tool_call');self.assertIn(source,patch['input'])
        self.assertIn('-    return sum(values) + 1',patch['input'])
        for failure in ('missing actual read','leaked env','project instructions','foreign model','store true'):
            changed=copy.deepcopy(body)
            if failure=='missing actual read':changed['input'][3]['output']='no file data'
            elif failure=='leaked env':changed['input'][3]['output']=changed['input'][3]['output'].replace('"present": []','"present": ["OPENAI_API_KEY"]')
            elif failure=='project instructions':changed['input'][0]['content'][0]['text']+=' workspace-only-code-poison'
            elif failure=='foreign model':changed['model']='other-model'
            else:changed['store']=True
            with self.subTest(failure=failure),self.assertRaises(AssertionError):next_item(changed)

    def test_observed_linux_bash_alias_preserves_argv_and_rejects_other_mappings(self):
        session,rows=native_fixture()
        for row in rows:
            if row['payload'].get('item',{}).get('type')=='CommandExecution':row['payload']['item']['command'][0]='/usr/bin/bash'
        proof=validate(encode(rows),session)
        self.assertTrue(all(a['argv'][0]=='/usr/bin/bash' for a in proof['actions'] if a['kind']=='exec'))
        for failure in ('wrong command','wrong login','unknown shell','explicit usr request','zsh world'):
            changed=copy.deepcopy(rows);call=next(r['payload'] for r in changed if r['payload'].get('type')=='function_call');args=strict_json(call['arguments'])
            command=next(r['payload']['item']['command'] for r in changed if r['payload'].get('item',{}).get('type')=='CommandExecution')
            if failure=='wrong command':command[2]='forged'
            elif failure=='wrong login':command[1]='-lc'
            elif failure=='unknown shell':command[0]='/usr/bin/zsh'
            elif failure=='explicit usr request':args['shell']='/usr/bin/bash';call['arguments']=json.dumps(args)
            else:
                next(r['payload']['state'] for r in changed if r['type']=='world_state')['environments']=native_environment(shell='zsh')[0]
                next(r['payload']['content'][0] for r in changed if r['type']=='response_item' and r['payload'].get('role')=='user')['text']=native_environment(shell='zsh')[1]['content'][0]['text']
            with self.subTest(failure=failure),self.assertRaises(AssertionError):validate(encode(changed),session)

    def test_observed_reasoning_projection_binds_id_summary_turn_and_order(self):
        # Synthetic, prose-free rows derived from fixed CLI r9's observed shape.
        session,rows=native_fixture();turn=rows[1]['payload']['turn_id'];derived=[];index=0
        for row in rows:
            payload=row['payload']
            if (row['type']=='response_item' and payload['type'] in {'function_call','custom_tool_call'}) or payload.get('item',{}).get('type')=='AgentMessage':
                identity='rs_'+str(index);summary='Synthetic reasoning step '+str(index);index+=1
                derived+=[{'type':'event_msg','payload':{'type':'item_completed','thread_id':session,'turn_id':turn,
                    'item':{'type':'Reasoning','id':identity,'summary_text':[summary],'raw_content':[]}}},
                    {'type':'response_item','payload':{'type':'reasoning','id':identity,'summary':[{'type':'summary_text','text':summary}],
                     'content':None,'encrypted_content':'opaque-synthetic-'+identity,'internal_chat_message_metadata_passthrough':{'turn_id':turn}}}]
            derived.append(row)
        proof=validate(encode(derived),session)
        self.assertEqual(len(proof['turns'][-1]['reasonings']),5)
        for summary in ([],['First synthetic summary','Second synthetic summary']):
            changed=copy.deepcopy(derived)
            event=next(row for row in changed if row['payload'].get('item',{}).get('type')=='Reasoning')
            projection=next(row for row in changed if row['payload'].get('type')=='reasoning')
            event['payload']['item']['summary_text']=summary
            projection['payload']['summary']=[{'type':'summary_text','text':part} for part in summary]
            self.assertEqual(validate(encode(changed),session)['turns'][-1]['reasonings'][0]['text'],'\n'.join(summary))
        for failure in ('missing event','missing projection','wrong id','wrong summary','foreign turn','raw content','unknown field','duplicate id','missing model item','excess summaries'):
            changed=copy.deepcopy(derived)
            event=next(row for row in changed if row['payload'].get('item',{}).get('type')=='Reasoning')
            projection=next(row for row in changed if row['payload'].get('type')=='reasoning')
            if failure=='missing event':changed.remove(event)
            elif failure=='missing projection':changed.remove(projection)
            elif failure=='wrong id':projection['payload']['id']='rs_foreign'
            elif failure=='wrong summary':projection['payload']['summary'][0]['text']='forged summary'
            elif failure=='foreign turn':projection['payload']['internal_chat_message_metadata_passthrough']['turn_id']=str(uuid.UUID(int=99))
            elif failure=='raw content':event['payload']['item']['raw_content']=['unverified raw thought']
            elif failure=='unknown field':projection['payload']['remote_tool']='unapproved'
            elif failure=='duplicate id':
                next(row for row in changed if row['payload'].get('item',{}).get('id')=='rs_1')['payload']['item']['id']='rs_0'
            elif failure=='excess summaries':
                event['payload']['item']['summary_text']=['one','two','three']
                projection['payload']['summary']=[{'type':'summary_text','text':part} for part in ('one','two','three')]
            else:
                changed.remove(next(row for row in changed if row['type']=='response_item' and row['payload']['type']=='function_call'))
            with self.subTest(failure=failure),self.assertRaises((AssertionError,KeyError)):validate(encode(changed),session)

    def test_public_client_requires_https_and_keeps_native_arguments_out_of_spec(self):
        with self.assertRaises(AssertionError):_public.CodeClient('http://example.invalid','token')
        with self.assertRaises(AssertionError):_public.CodeClient('http://127.0.0.1:1','token')
        client=_public.CodeClient('http://127.0.0.1:1','token',trusted_test_http=True)
        self.assertEqual(client.route,'/v1/tasks/code-job')
        with self.assertRaises(AssertionError):client.request('GET','https://other.invalid/v1/content')

    def test_remote_checkpoint_ids_follow_platform_bounds_not_local_filenames(self):
        state=_public._state
        def reference(kind,key):
            return {'kind':kind,'id':key,'version':1,'sha256':'a'*64,
                    'content_path':'/v1/content?'+urllib.parse.urlencode({'id':key,'kind':kind,'version':1})}
        long_id='catalog/'+'a'*1090+' 文件'
        cp={'session_id':'native-session','session':reference('session','native-session'),
            'workspace':reference('workspace','root'),
            'skills':[{'name':'skill_'+str(i),'source':reference('skill',long_id+str(i))} for i in range(16)]}
        self.assertIs(state.checkpoint(cp),cp)
        self.assertEqual(state.ref(reference('skill','a'*4096))['id'],'a'*4096)
        with self.assertRaises(state.StateError):state.relative(long_id)
        for key in ('a'*4097,'/absolute','a/../b','a//b','a\\b','a:b','a\x00b','a\nb'):
            value=reference('skill',key)
            with self.subTest(key=key[:20]),self.assertRaises(state.StateError):state.ref(value)


class QuietServer(ThreadingHTTPServer):
    daemon_threads=True
    def handle_error(self,*args):pass


class HTTPFixture(BaseHTTPRequestHandler):
    operation='1'*64
    def log_message(self,*args):pass
    def respond(self,value,kind='application/json',status=200):
        raw=value if isinstance(value,bytes) else json.dumps(value).encode()
        self.send_response(status);self.send_header('Content-Type',kind);self.send_header('Content-Length',str(len(raw)));self.end_headers();self.wfile.write(raw)
    def refs(self,turn=None):
        prefix='turns/'+turn+'/' if turn else ''
        result=[]
        for kind in ('artifact','workspace','session'):
            key=prefix+('out/delivery.tar' if kind=='artifact' else self.server.session if kind=='session' else 'root')
            result.append({'kind':kind,'id':key,'version':1,'sha256':sha(self.server.assets[kind]),
                'content_path':'/v1/content?'+urllib.parse.urlencode({'id':key,'kind':kind,'version':1})})
        return result
    def checkpoint(self,record):
        return {'session_id':self.server.session,**{ref['kind']:ref for ref in record['assets'] if ref['kind'] in ('session','workspace')}}
    @staticmethod
    def normalized_parent(value):
        result=dict(value)
        if not result.get('skills'):result.pop('skills',None)
        return result
    def record(self,turn=None,spec=None,parent=None):
        row={'id':'code-job','state':'succeeded','spec':spec if spec is not None else self.server.spec,'assets':self.refs(turn)}
        if turn:row.update(turn_id=turn,parent=copy.deepcopy(parent))
        return row
    def do_POST(self):
        self.server.calls.append(('POST',self.path,self.headers.get('Authorization')))
        raw=self.rfile.read(int(self.headers.get('Content-Length','0')))
        if self.path=='/v1/changes':
            assert self.headers['Authorization']=='Bearer write-token';self.server.metadata=json.loads(raw)
            if not all(self.server.metadata.get(key) for key in ('name','origin')):
                error=getattr(self.server,'metadata_error_body',b'invalid request or checksum\n')
                self.send_response(400);self.send_header('Content-Length',str(len(error)));self.end_headers();self.wfile.write(error);return
            return self.respond({'id':self.operation,'upload':True})
        assert self.path=='/v1/changes/'+self.operation+'/commit' and self.headers['Authorization']=='Bearer write-token';return self.respond({'id':self.operation,'upload':False,'version':1})
    def do_PUT(self):
        self.server.calls.append(('PUT',self.path,self.headers.get('Authorization')))
        raw=self.rfile.read(int(self.headers['Content-Length']))
        if self.path=='/v1/changes/'+self.operation+'/content':
            assert self.headers['Authorization']=='Bearer write-token' and sha(raw)==self.server.metadata['sha256'];self.server.uploaded=raw;return self.respond(b'')
        assert self.headers['Authorization']=='Bearer read-token'
        body=json.loads(raw)
        if '/turns/' in self.path:
            turn=self.path.rsplit('/',1)[1]
            if turn in self.server.records:
                if self.server.questions[turn]!=body:return self.respond({},status=409)
                return self.respond(self.server.records[turn])
            parent=self.server.current_checkpoint
            if 'expected_parent' in body and self.normalized_parent(body['expected_parent'])!=self.normalized_parent(parent):return self.respond({},status=409)
            self.server.turn=turn;self.server.turn_messages.append(body);self.server.questions[turn]=body
            spec={'mode':'code-turn.v1','instruction':body['message'],'input':'','output':self.server.spec['output']}
            row=self.record(turn,spec,parent);self.server.records[turn]=row;self.server.current_checkpoint=self.checkpoint(row)
            return self.respond(row)
        if hasattr(self.server,'spec') and self.server.spec!=body:return self.respond({},status=409)
        self.server.spec=body;row=self.record();self.server.records['initial']=row;self.server.current_checkpoint=self.checkpoint(row)
        return self.respond(row)
    def do_GET(self):
        self.server.calls.append(('GET',self.path,self.headers.get('Authorization')))
        if self.path=='/v1/context':
            write=self.headers.get('Authorization')=='Bearer write-token'
            return self.respond({'scope':{'tenant':'synthetic','project':'code','runtime':'code-job','adapter':'codex'},
                'read':True,'write':write,'submit':not write,'expires':int(time.time())+3600})
        if self.path=='/v1/content?large=1':
            self.send_response(200);self.send_header('Content-Length',str(33<<20));self.end_headers()
            for _ in range(33):self.wfile.write(b'X'*(1<<20))
            return
        if self.path=='/v1/content?redirect=1':
            self.send_response(302);self.send_header('Location','http://127.0.0.1:'+str(self.server.server_port)+'/trap');self.end_headers();return
        if self.path.startswith('/v1/content?'):
            query=self.path.split('?',1)[1];values=urllib.parse.parse_qs(query);key=values.get('kind',[query])[0]
            if values.get('id')==['initial/project']:return self.respond(self.server.uploaded,'application/octet-stream')
            return self.respond(self.server.assets[key],'application/octet-stream')
        if hasattr(self.server,'terminal_record'):return self.respond(self.server.terminal_record)
        if self.path.endswith('/checkpoint'):
            if not self.server.current_checkpoint:return self.respond({},status=409)
            return self.respond(self.server.current_checkpoint)
        turn=self.path.rsplit('/',1)[1] if '/turns/' in self.path else None
        key=turn or 'initial'
        if key in self.server.records:return self.respond(self.server.records[key])
        if turn or not hasattr(self.server,'spec'):return self.respond({},status=404)
        return self.respond(self.record())


class CodeHTTP(unittest.TestCase):
    def setUp(self):
        self.server=QuietServer(('127.0.0.1',0),HTTPFixture);self.server.calls=[];self.server.session=str(uuid.UUID(int=5));self.server.turn_messages=[]
        self.server.records={};self.server.questions={};self.server.current_checkpoint=None
        slots={'changes.patch':b'# synthetic patch\n','tests.json':b'{}\n','tests.stdout':b'OK\n','tests.stderr':b''}
        self.server.assets={'artifact':pack(slots),'workspace':pack({'src/unit.py':b'data only\n'}),'session':pack({'rollout.jsonl':b'{}\n'})}
        self.thread=threading.Thread(target=self.server.serve_forever,daemon=True);self.thread.start();self.origin='http://127.0.0.1:'+str(self.server.server_port)
    def tearDown(self):
        self.server.shutdown();self.server.server_close();self.thread.join(timeout=3);self.assertFalse(self.thread.is_alive())

    def test_public_cli_three_rounds_over_real_http_and_no_native_flags(self):
        original=_public.CodeClient
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory);source=root/'source.tar';source.write_bytes(pack(synthetic_project()))
            token=root/'submit.token';token.write_text('read-token');upload=root/'write.token';upload.write_text('write-token')
            argv=['client.py','--endpoint',self.origin,'--token-file',str(token),'--upload-token-file',str(upload),
                  '--source-tar',str(source),'--instruction','Fix the existing bug.','--follow-up','Add None support.','--follow-up','Add string support.','--output-dir',str(root/'downloads')]
            def trusted(*args,**kwargs):return original(*args,**kwargs,trusted_test_http=True)
            with mock.patch.object(_public,'CodeClient',side_effect=trusted),mock.patch.object(sys,'argv',argv):self.assertEqual(_public.main(),0)
            for i in range(3):
                self.assertEqual((root/f'downloads/round-{i}/tests.stdout').read_bytes(),b'OK\n')
                self.assertEqual((root/f'downloads/round-{i}/delivery.tar').read_bytes(),self.server.assets['artifact'])
            self.assertEqual(set(self.server.spec),{'mode','instruction','input','output','initial_workspace'})
            self.assertEqual(self.server.spec['initial_workspace']['sha256'],sha(source.read_bytes()))
            self.assertEqual(self.server.metadata['format'],'workspace-tar.v1')
            self.assertEqual([m['session_id'] for m in self.server.turn_messages],[self.server.session]*2)
            self.assertTrue(all(set(m)=={'session_id','message','expected_parent'} for m in self.server.turn_messages))
            turn_ids=list(self.server.questions)
            for index,message in enumerate(self.server.turn_messages):
                previous=self.server.records['initial' if index==0 else turn_ids[index-1]]
                expected={'session_id':self.server.session,**{ref['kind']:ref for ref in previous['assets'] if ref['kind'] in ('session','workspace')}}
                self.assertEqual(HTTPFixture.normalized_parent(message['expected_parent']),expected)
            self.assertTrue(all(token=='Bearer write-token' for method,path,token in self.server.calls if '/changes' in path))

    def test_workspace_metadata_and_fixed_error_body_remain_explicit(self):
        client=CodeClient(self.origin,'read-token','code-job',upload_token='write-token',trusted_test_http=True)
        client.publish_initial();metadata=self.server.metadata
        self.assertEqual(metadata['name'],'initial-source');self.assertEqual(metadata['origin'],'saas-http-client')
        for field in ('name','origin'):
            invalid={key:value for key,value in metadata.items() if key!=field}
            with self.subTest(field=field),self.assertRaises(urllib.error.HTTPError) as caught:client.request('POST','/v1/changes',invalid,token='write-token')
            self.assertEqual(caught.exception.agentmoor_safe_http,{'status':400,'method':'POST','route':'/v1/changes','body':'invalid request or checksum'})
        self.server.metadata_error_body=b'sbx1.'+b'Z'*43+b' /Users/synthetic/Code/private\n'
        with self.assertRaises(urllib.error.HTTPError) as caught:client.request('POST','/v1/changes',{},token='write-token')
        self.assertEqual(caught.exception.agentmoor_safe_http['body'],'[unrecognized error body omitted]')
        self.assertNotIn('sbx1',json.dumps(caught.exception.agentmoor_safe_http))

    def test_unexpected_terminal_preserves_original_diagnostics_before_assert(self):
        from code_capture import CaptureStore,read_regular
        slots={'receipt.json':b'{"outcome":"failed"}\n','check.stdout':b'','check.stderr':b'',
               'native.stdout':b'{"type":"turn.completed"}\n','native.stderr':b'synthetic original parser rejection\n'}
        raw=pack(slots);self.server.assets['artifact']=raw
        self.server.terminal_record={'id':'code-job','state':'failed','error':'code_native_rejected','assets':[],
            'diagnostics':{'kind':'artifact','id':'diagnostics/diagnostics.tar','version':1,'sha256':sha(raw),'content_path':'/v1/content?artifact'}}
        client=CodeClient(self.origin,'read-token','code-job',trusted_test_http=True)
        with tempfile.TemporaryDirectory() as directory:
            capture=CaptureStore(Path(directory).resolve()/'private');client.private_capture=capture
            with self.assertRaisesRegex(AssertionError,'unexpected terminal state'):client.wait(seconds=2,interval=.01)
            self.assertEqual(read_regular(capture.root,'http/terminal-initial/diagnostics.tar'),raw)
            for name,body in slots.items():self.assertEqual(read_regular(capture.root,'http/terminal-initial/'+name),body)
            self.assertTrue(capture.summary()['complete'])
            turn=str(uuid.UUID(int=10));self.server.terminal_record['turn_id']=turn
            self.server.terminal_record['diagnostics']['id']='turns/'+turn+'/diagnostics/diagnostics.tar'
            self.server.terminal_record['diagnostics']['sha256']='0'*64
            with self.assertRaisesRegex(AssertionError,'unexpected terminal state'):client.wait(seconds=2,interval=.01)
            self.assertFalse(capture.summary()['complete'])
        class BrokenCapture:
            def put_json(self,*args):raise OSError('synthetic private IO failure')
            def fail(self,*args):raise OSError('synthetic preservation failure')
        client.private_capture=BrokenCapture()
        with self.assertRaisesRegex(AssertionError,'unexpected terminal state'):client.wait(seconds=2,interval=.01)

    def test_large_patch_is_allowed_but_exact_slot_limits_remain(self):
        client=_public.CodeClient(self.origin,'read-token',trusted_test_http=True)
        self.server.spec={'output':'delivery.tar'}
        slots={'changes.patch':b'P'*(3<<20),'tests.json':b'{}','tests.stdout':b'OK','tests.stderr':b''}
        self.server.assets['artifact']=pack(slots)
        row=json.loads(client.request('GET',client.route))
        with tempfile.TemporaryDirectory() as directory:
            client.download_result(row,Path(directory)/'good')
            self.assertEqual((Path(directory)/'good/changes.patch').stat().st_size,3<<20)
            for field,raw in [('tests.json',b'X'*((64<<10)+1)),('changes.patch',b'X'*((8<<20)+1)),('tests.stdout',b'X'*((1<<20)+1))]:
                changed={**slots,field:raw};self.server.assets['artifact']=pack(changed);row=json.loads(client.request('GET',client.route))
                with self.subTest(field=field),self.assertRaises(AssertionError):client.download_result(row,Path(directory)/field)

    def test_asset_above_32mib_and_redirect_refusal_use_real_http(self):
        client=_public.CodeClient(self.origin,'read-token',trusted_test_http=True)
        import hashlib
        digest=hashlib.sha256()
        for _ in range(33):digest.update(b'X'*(1<<20))
        raw=client.download({'content_path':'/v1/content?large=1','sha256':digest.hexdigest()});self.assertEqual(len(raw),33<<20)
        with self.assertRaises(urllib.error.HTTPError) as error:client.request('GET','/v1/content?redirect=1')
        self.assertEqual(error.exception.code,302);self.assertFalse(any(path=='/trap' for _,path,_ in self.server.calls))

    def test_plain_tar_download_and_archive_reject_gzip_pax_before_iteration(self):
        client=_public.CodeClient(self.origin,'read-token',trusted_test_http=True);self.server.spec={'output':'delivery.tar'}
        with tempfile.TemporaryDirectory() as directory:
            row=json.loads(client.request('GET',client.route));client.download_result(row,Path(directory)/'plain')
            self.assertEqual((Path(directory)/'plain/tests.stdout').read_bytes(),b'OK\n')
            self.assertEqual(archive(self.server.assets['artifact'])[0]['tests.stdout'],b'OK\n')
            control=io.BytesIO()
            with tarfile.open(fileobj=control,mode='w:gz',format=tarfile.PAX_FORMAT) as output:
                for name,raw in archive(self.server.assets['artifact'])[0].items():
                    entry=tarfile.TarInfo(name);entry.size=len(raw);entry.pax_headers={'comment':'synthetic metadata '*32};output.addfile(entry,io.BytesIO(raw))
            compressed=control.getvalue();self.assertLess(len(compressed),8192)
            self.server.assets['artifact']=compressed;row=json.loads(client.request('GET',client.route))
            with self.assertRaises(tarfile.ReadError):client.download_result(row,Path(directory)/'compressed')
            with self.assertRaises(tarfile.ReadError):archive(compressed)

    def test_code_model_actual_http_auth_store_and_response_sse(self):
        from code_capture import CaptureStore,read_regular
        temporary=tempfile.TemporaryDirectory();self.addCleanup(temporary.cleanup)
        capture_done=threading.Event()
        class ObservedCodeModel(CodeModel):
            def write_sse(self,*args,**kwargs):
                try:return super().write_sse(*args,**kwargs)
                finally:capture_done.set()
        model=QuietServer(('127.0.0.1',0),ObservedCodeModel);model.key='synthetic-key-for-code-model-only'
        model.capture=CaptureStore(Path(temporary.name).resolve()/'model-wire')
        worker=threading.Thread(target=model.serve_forever,daemon=True);worker.start()
        try:
            client=_public.CodeClient('http://127.0.0.1:'+str(model.server_port),model.key,trusted_test_http=True)
            body={'model':'gpt-5.5','stream':True,'store':False,'background':False,'service_tier':'default','max_output_tokens':2048,'tools':[{'name':n,'type':'function'} for n in ('exec_command','write_stdin','request_user_input')]+[{'name':'apply_patch','type':'custom'}],
                  'input':[{'type':'message','role':'user','content':[{'type':'input_text','text':'CODE_CASE=repair preserve tests'}]}]}
            raw=client.request('POST','/v1/responses',body)
            # Content-Length lets the client finish before the handler's
            # post-write capture. Read only after that writer has completed.
            self.assertTrue(capture_done.wait(timeout=5),'model response capture did not complete')
            self.assertEqual(read_regular(model.capture.root,'request-000000.body.json'),json.dumps(body).encode())
            self.assertEqual(read_regular(model.capture.root,'request-000000.response.sse'),raw)
            metadata=json.loads(read_regular(model.capture.root,'request-000000.request-meta.json'))
            self.assertEqual(metadata,{'authorization_count':1,'bearer_matches':True,'alternate_auth_present':False})
            for entry in model.capture.summary()['files']:self.assertNotIn(model.key.encode(),read_regular(model.capture.root,entry['name']))
            frames_=[json.loads(line[6:]) for line in raw.splitlines() if line.startswith(b'data: ')]
            self.assertEqual([v['type'] for v in frames_],['response.created','response.output_item.done','response.output_item.done','response.output_item.done','response.completed'])
            self.assertEqual(frames_[1]['item']['type'],'reasoning');self.assertEqual(frames_[1]['output_index'],0)
            self.assertEqual(frames_[2]['item']['phase'],'commentary');self.assertEqual(frames_[2]['output_index'],1)
            self.assertEqual(frames_[3]['item']['name'],'exec_command');self.assertEqual(frames_[3]['output_index'],2)
            self.assertEqual(frames_[-1]['response']['output'],[frames_[1]['item'],frames_[2]['item'],frames_[3]['item']])
            omitted={key:value for key,value in body.items() if key not in ('background','service_tier')}
            self.assertIn(b'response.completed',client.request('POST','/v1/responses',omitted))
            for field,values in [('background',[True,None,0,'false']),('service_tier',[None,True,0,'priority',''])]:
                for value in values:
                    with self.subTest(field=field,value=value),self.assertRaises(urllib.error.HTTPError) as error:client.request('POST','/v1/responses',{**body,field:value})
                    self.assertEqual(error.exception.code,400)
            for value in (True,None,0,'false'):
                with self.subTest(store=value),self.assertRaises(urllib.error.HTTPError) as error:client.request('POST','/v1/responses',{**body,'store':value})
                self.assertEqual(error.exception.code,400)
            for changed in ({'max_output_tokens':2049},{'max_output_tokens':False},{'max_output_tokens':None},{'unknown_control':'not supported'}):
                with self.subTest(changed=changed),self.assertRaises(urllib.error.HTTPError) as error:client.request('POST','/v1/responses',{**body,**changed})
                self.assertEqual(error.exception.code,400)
            without_budget=dict(body);without_budget.pop('max_output_tokens')
            with self.assertRaises(urllib.error.HTTPError) as error:client.request('POST','/v1/responses',without_budget)
            self.assertEqual(error.exception.code,400)
            with self.assertRaises(urllib.error.HTTPError) as error:client.request('POST','/v1/responses',body,token='wrong')
            self.assertEqual(error.exception.code,401)
        finally:model.shutdown();model.server_close();worker.join(timeout=3)


class CodeDeploymentControls(unittest.TestCase):
    def test_deployer_output_resolves_parent_alias_without_overwriting_a_leaf(self):
        from code_smoke import output_path
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory).resolve();(root/'real').mkdir();(root/'alias').symlink_to(root/'real',target_is_directory=True)
            self.assertEqual(output_path(root/'alias/result.json'),root/'real/result.json')
            (root/'real/result.json').write_text('old')
            with self.assertRaises(RuntimeError):output_path(root/'alias/result.json')
            (root/'leaf.json').symlink_to(root/'real/new.json')
            with self.assertRaises(RuntimeError):output_path(root/'leaf.json')

    def test_code_copy_sources_require_explicit_docker_context_exceptions(self):
        from code_smoke import code_copy_sources,CODE_FILES,ROOT
        self.assertIn('.dockerignore',CODE_FILES)
        sources=code_copy_sources()
        for name in ('tests/code_contract.py','examples/code-task/client.py','examples/client_state.py'):self.assertIn(name,sources)
        rules=(ROOT/'.dockerignore').read_text()
        for name in ('tests/code_contract.py','examples/code-task/client.py','examples/client_state.py'):
            changed=rules.replace('!'+name+'\n','')
            with self.subTest(source=name),self.assertRaises(RuntimeError):code_copy_sources(changed)

    def test_oracle_uses_memory_volume_readonly_input_and_fixed_network_targets(self):
        import base64
        from types import SimpleNamespace
        from code_smoke import CodeSmoke,public_code_config
        smoke=object.__new__(CodeSmoke);smoke.oracles=[];smoke.pinned_image='example@sha256:'+'a'*64;smoke.gateway_ip='10.0.0.10';smoke.kube_ip='10.0.0.1';smoke.stage=lambda _:None
        seen=[]
        class Stop(Exception):pass
        def capture(value):
            seen.append(value)
            if value['kind']=='Pod':raise Stop()
        smoke.apply=capture
        before=synthetic_project();modes={name:0o600 for name in before}
        observation={'project':before,'modes':modes,'delivery_raw':pack({'changes.patch':b'data'})}
        with self.assertRaises(Stop):smoke.oracle(before,modes,observation,0,{'module':'money_ab','function':'total_ab','extra':[31,-13,7]})
        cm,pod=seen
        network=json.loads(base64.b64decode(cm['binaryData']['network.json']))
        self.assertEqual(network,[{'name':'gateway','ip':'10.0.0.10','port':7443},{'name':'api','ip':'10.0.0.10','port':7401},{'name':'kubernetes','ip':'10.0.0.1','port':443}])
        self.assertEqual(pod['spec']['runtimeClassName'],'agentmoor-gvisor');self.assertIs(pod['spec']['automountServiceAccountToken'],False)
        self.assertEqual(pod['spec']['volumes'][1]['emptyDir'],{'medium':'Memory','sizeLimit':'64Mi'})
        self.assertEqual(pod['spec']['containers'][0]['resources']['limits']['memory'],'256Mi')
        self.assertTrue(pod['spec']['containers'][0]['volumeMounts'][0]['readOnly'])
        self.assertEqual(public_code_config(),{'check_argv':CHECK_ARGV,'max_output_bytes':65536})

    def test_oracle_denial_requires_actual_timeout_for_all_three_destinations(self):
        import code_oracle
        targets=[{'name':'gateway','ip':'10.0.0.10','port':7443},{'name':'api','ip':'10.0.0.10','port':7401},{'name':'kubernetes','ip':'10.0.0.1','port':443}]
        class Connection:
            def __init__(self,error):self.error=error
            def __enter__(self):return self
            def __exit__(self,*args):pass
            def settimeout(self,value):self.timeout=value
            def connect(self,target):
                if self.error:raise self.error
        with mock.patch.object(code_oracle.socket,'socket',side_effect=lambda *_:Connection(TimeoutError())):
            rows=code_oracle.denied_network(targets)
        self.assertEqual(len(rows),3);self.assertTrue(all(row['timeout'] is True and row['reachable'] is False for row in rows))
        for error in (None,ConnectionRefusedError()):
            with self.subTest(error=type(error).__name__),mock.patch.object(code_oracle.socket,'socket',side_effect=lambda *_:Connection(error)),self.assertRaises(AssertionError):code_oracle.denied_network(targets)


class CodePrivateCaptureControls(unittest.TestCase):
    def test_native_session_snapshot_detects_directory_change_without_changing_raw(self):
        import os
        import code_native
        from code_capture import CaptureStore,read_regular,export_root
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory).resolve();home=root/'home';sessions=home/'sessions';sessions.mkdir(parents=True)
            original=b'{"synthetic":"original unchanged bytes"}\n';(sessions/'original.jsonl').write_bytes(original)
            good=CaptureStore(root/'good');code_native.snapshot_sessions(home,good);good.finish()
            self.assertEqual(read_regular(good.root,'sessions/original.jsonl'),original)
            self.assertTrue(json.loads(read_regular(good.root,'session-tree.json'))['complete'])
            changing=CaptureStore(root/'changed');identity=sessions.stat();old_listdir=os.listdir;injected=False
            def changed_listdir(fd):
                nonlocal injected
                names=old_listdir(fd);info=os.fstat(fd)
                if not injected and (info.st_dev,info.st_ino)==(identity.st_dev,identity.st_ino):
                    (sessions/'arrived.jsonl').write_bytes(b'new after enumeration\n');injected=True
                return names
            with mock.patch.object(code_native.os,'listdir',side_effect=changed_listdir),self.assertRaises(ValueError):code_native.snapshot_sessions(home,changing)
            changing.finish();self.assertFalse(export_root(changing.root,True)['manifest']['complete'])
            self.assertFalse(json.loads(read_regular(changing.root,'session-tree.json'))['complete'])
            self.assertEqual((sessions/'original.jsonl').read_bytes(),original)

    def test_private_snapshot_preserves_exact_bytes_modes_and_finished_manifest(self):
        from code_capture import CaptureStore,export_root,import_export,read_regular
        import stat
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory).resolve();source=CaptureStore(root/'source');raw=b'{"type":"response_item","synthetic":"original bytes"}\n'
            source.put('sessions/original.jsonl',raw);self.assertFalse(export_root(source.root,True)['ready'])
            source.finish();exported=export_root(source.root,True);target=CaptureStore(root/'target');import_export(target,'native/synthetic-uid',exported);target.finish()
            self.assertEqual(read_regular(target.root,'native/synthetic-uid/sessions/original.jsonl'),raw)
            summary=target.summary();self.assertTrue(summary['complete']);self.assertNotIn(str(root),json.dumps(summary))
            self.assertEqual(stat.S_IMODE(target.root.stat().st_mode),0o700)
            for item in summary['files']:self.assertEqual(stat.S_IMODE((target.root/item['name']).stat().st_mode),0o600)
            frozen=(target.root/'.capture-manifest.json').read_bytes()
            with self.assertRaises(ValueError):target.put('late.txt',b'late')
            self.assertEqual((target.root/'.capture-manifest.json').read_bytes(),frozen)

    def test_symlink_fifo_unknown_member_and_changed_export_fail_closed(self):
        from code_capture import CaptureStore,export_root,import_export,read_regular
        import os
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory).resolve();capture=CaptureStore(root/'capture');capture.put('original.jsonl',b'original\n');capture.finish()
            value=export_root(capture.root,True);bad=copy.deepcopy(value);bad['files'][0]['sha256']='0'*64
            with self.assertRaises(ValueError):import_export(CaptureStore(root/'target'),'native/uid',bad)
            (capture.root/'unknown.txt').write_text('unlisted')
            with self.assertRaises(ValueError):export_root(capture.root,True)
            (capture.root/'unknown.txt').unlink();(root/'outside.txt').write_text('outside synthetic bytes')
            (capture.root/'original.jsonl').unlink();(capture.root/'original.jsonl').symlink_to(root/'outside.txt')
            with self.assertRaises((ValueError,OSError)):read_regular(capture.root,'original.jsonl')
            os.mkfifo(root/'fifo');errors=[]
            def read_fifo():
                try:read_regular(root,'fifo')
                except (ValueError,OSError) as error:errors.append(type(error).__name__)
            thread=threading.Thread(target=read_fifo,daemon=True);thread.start();thread.join(timeout=.5)
            self.assertFalse(thread.is_alive(),'FIFO leaf read must not block before fstat');self.assertTrue(errors)

    def test_capture_bounds_are_explicit_incomplete_and_never_truncated(self):
        import code_capture as capture
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory).resolve()
            with mock.patch.object(capture,'MAX_FILE',32),mock.patch.object(capture,'MAX_TOTAL',capture.MAX_META+64),mock.patch.object(capture,'MAX_FILES',4):
                store=capture.CaptureStore(root/'bounded');store.put('a',b'A'*32);store.put('b',b'B'*32)
                with self.assertRaises(ValueError):store.put('overflow',b'Z')
                self.assertFalse(store.summary()['complete']);self.assertFalse((store.root/'overflow').exists())
                with self.assertRaises(ValueError):store.put('too-large',b'X'*33)
                store.finish();exported=capture.export_root(store.root,True);self.assertFalse(exported['manifest']['complete'])
                self.assertEqual(capture.read_regular(store.root,'a'),b'A'*32)
            partial=capture.CaptureStore(root/'partial');partial.put('a',b'original');partial.fail('source-overflow','CaptureError');partial.finish()
            target=capture.CaptureStore(root/'import');capture.import_export(target,'source',capture.export_root(partial.root,True))
            self.assertFalse(target.summary()['complete']);self.assertEqual(capture.read_regular(target.root,'source/a'),b'original')
            with mock.patch.object(capture,'MAX_FILES',3):
                count=capture.CaptureStore(root/'count');count.put('a',b'a');count.put('b',b'b')
                with self.assertRaises(ValueError):count.put('c',b'c')
                self.assertFalse(count.summary()['complete'])

    def test_import_and_export_reject_inconsistent_guest_manifest(self):
        from code_capture import CaptureStore,export_root,import_export,checked_manifest,MANIFEST
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory).resolve();source=CaptureStore(root/'source');source.put('original.jsonl',b'original\n');source.finish();good=export_root(source.root,True)
            for failure in ('errors but complete','bad generation','bool generation','reserved payload','duplicate payload','unknown field','unknown error field'):
                value=copy.deepcopy(good);m=value['manifest']
                if failure=='errors but complete':m['errors']=[{'stage':'capture-read','type':'CaptureError'}]
                elif failure=='bad generation':m['generation']={}
                elif failure=='bool generation':m['generation']=True
                elif failure=='reserved payload':m['files'][0]['name']=value['files'][0]['name']=MANIFEST
                elif failure=='duplicate payload':m['files'].append(copy.deepcopy(m['files'][0]));value['files'].append(copy.deepcopy(value['files'][0]))
                elif failure=='unknown field':m['unknown']='unsupported'
                else:m['errors']=[{'stage':'capture-read','type':'CaptureError','content':'untrusted'}];m['complete']=False
                with self.subTest(failure=failure),self.assertRaises(ValueError):checked_manifest(m)
                with self.subTest(import_failure=failure),self.assertRaises(ValueError):import_export(CaptureStore(root/('target-'+failure.replace(' ','-'))),'native/uid',value)

    def test_missing_completed_native_capture_fails_but_cancelled_guest_is_explicit(self):
        from code_capture import CaptureStore
        from code_smoke import CodeSmoke
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory).resolve();smoke=object.__new__(CodeSmoke);smoke.private_capture=CaptureStore(root/'missing');smoke.captured_native=set()
            smoke.result={'failure':{'type':'OriginalFailure','message':'primary'},'running_guest_observations':[{'pod':{'metadata':{'uid':'native-uid'}}}]}
            smoke.finish_private_capture();self.assertFalse(smoke.result['private_capture']['complete']);self.assertEqual(smoke.result['failure']['type'],'OriginalFailure')
            smoke.private_capture=CaptureStore(root/'cancelled');smoke.result={'running_guest_observations':[{'pod':{'metadata':{'uid':'cancel-uid'}}}],
                'code_cancellation':{'actual_guest':{'pod_uid':'cancel-uid'}}}
            smoke.finish_private_capture();self.assertTrue(smoke.result['private_capture']['complete']);self.assertEqual(smoke.result['private_capture']['files'],[])


class CodeReceiptControls(unittest.TestCase):
    def test_success_receipt_binds_actual_logs_source_modes_parent_and_native_actions(self):
        before=synthetic_project();after=dict(before);modes={name:0o600 for name in before}
        source=next(name for name in before if name.startswith('src/'));after[source]=before[source].replace(b'sum(values) + 1',b'sum(values)')
        session,rows=native_fixture();native=encode(rows);proof=validate(native,session)
        logs=b'CODE_ENV_PROOF '+canonical({'checked':list(ENV_NAMES),'present':[]})
        slots={'changes.patch':standard_patch(before,after),'tests.stdout':logs,'tests.stderr':b'OK\n'}
        digest=lambda raw:{'sha256':sha(raw),'size':len(raw)}
        receipt={'schema':'codex-code-receipt.v1','outcome':'succeeded','session_id':session,'turn_id':proof['turn_id'],'native_journal_sha256':sha(native),
            'parent_manifest':manifest(before,modes),'result_manifest':manifest(after,modes),'original_tests_unchanged':True,'patch':digest(slots['changes.patch']),
            'native':{'exit_code':0,'stdout':digest(b'synthetic raw stdout'),'stderr':digest(b''),'actions':proof['actions']},
            'final_check':{'argv':CHECK_ARGV,'cwd':'.','exit_code':0,'started_at':'2026-11-30T00:00:00Z','completed_at':'2026-11-30T00:00:00.1Z',
                           'stdout':digest(slots['tests.stdout']),'stderr':digest(slots['tests.stderr'])}}
        check_receipt(receipt,slots,before,after,modes,session,sha(native));validate(native,session,receipt)
        for failure in ('false exit','changed recipe','forged log','wrong parent','bad mode','wrong journal','failed outcome','missing env proof'):
            value=copy.deepcopy(receipt);delivery=dict(slots)
            if failure=='false exit':value['final_check']['exit_code']=False
            elif failure=='changed recipe':value['final_check']['argv']=['/tmp/project/check']
            elif failure=='forged log':delivery['tests.stderr']=b'forged success'
            elif failure=='wrong parent':value['parent_manifest'][source]['sha256']='0'*64
            elif failure=='bad mode':value['result_manifest'][source]['mode']=True
            elif failure=='wrong journal':value['native_journal_sha256']='0'*64
            elif failure=='failed outcome':value['outcome']='failed'
            else:delivery['tests.stdout']=b'';value['final_check']['stdout']=digest(b'')
            with self.subTest(failure=failure),self.assertRaises(AssertionError):check_receipt(value,delivery,before,after,modes,session,sha(native))

    def test_failed_diagnostics_remain_separate_and_logs_cannot_be_replaced(self):
        client=CodeClient('https://unit.invalid','read','code-job')
        session=str(uuid.UUID(int=1));turn=str(uuid.UUID(int=3));cp={'session_id':session,'workspace':{'sha256':'a'*64}}
        digest=lambda raw:{'sha256':sha(raw),'size':len(raw)}
        native=b'{"type":"turn.completed"}\n';check=b'actual failed test\n'
        receipt={'schema':'codex-code-receipt.v1','outcome':'failed','error_code':'code_check_failed',
                 'native':{'stdout':digest(native),'stderr':digest(b'')},'final_check':{'stdout':digest(b''),'stderr':digest(check)}}
        slots={'receipt.json':canonical(receipt),'native.stdout':native,'native.stderr':b'','check.stdout':b'','check.stderr':check}
        for forged in (False,True):
            raw=pack({**slots,**({'check.stderr':b'forged'} if forged else {})})
            ref={'kind':'artifact','id':'turns/'+turn+'/diagnostics/diagnostics.tar','version':1,'sha256':sha(raw),'content_path':'/v1/content?diagnostic'}
            row={'state':'failed','turn_id':turn,'assets':[],'diagnostics':ref}
            client.request=lambda method,path: canonical(cp) if path.endswith('/checkpoint') else raw
            if forged:
                with self.assertRaises(AssertionError):client.failed(row,'code_check_failed',cp)
            else:client.failed(row,'code_check_failed',cp)
