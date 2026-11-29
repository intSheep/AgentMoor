"""Independent fixed Codex ordinary exec/custom-patch journal oracle."""
from pathlib import PurePosixPath
import re
import urllib.parse
import uuid

from code_contract import sha, strict_json


def records(raw):
    assert isinstance(raw,bytes) and 0<len(raw)<=32<<20 and raw.endswith(b'\n') and b'\r' not in raw
    rows=[strict_json(line) for line in raw.splitlines()]
    assert rows and len(rows)<=50000
    return rows


def identity(value):
    assert str(uuid.UUID(value))==value
    return value


def absolute(value):
    assert isinstance(value,str) and value.startswith('/') and str(PurePosixPath(value))==value and '..' not in PurePosixPath(value).parts
    return value


def output_body(value):
    assert isinstance(value,str) and len(value.encode())<=2<<20
    match=re.search(r'(?:Process exited with code |Exit code: )(-?[0-9]+)\n',value)
    assert match and '\nOutput:\n' in value and 'Process running with session ID' not in value
    return int(match[1]),value.split('\nOutput:\n',1)[1]


def environment_local(environment,cwd):
    assert isinstance(environment,dict) and set(environment)=={'environments','current_date','timezone','filesystem'}
    assert set(environment['environments'])=={'local'}
    local=environment['environments']['local']
    assert set(local)=={'cwd','status','shell'} and local['cwd']==cwd and local['status']=='available' and local['shell'] in ('bash','zsh')
    assert environment['filesystem']=='<filesystem><workspace_roots><root>'+cwd+'</root></workspace_roots><permission_profile type="disabled"><file_system type="unrestricted" /></permission_profile></filesystem>'
    assert isinstance(environment['current_date'],str) and re.fullmatch(r'\d{4}-\d{2}-\d{2}',environment['current_date'])
    assert isinstance(environment['timezone'],str) and re.fullmatch(r'[A-Za-z0-9_+/-]{1,64}',environment['timezone'])
    expected=('<environment_context>\n  <cwd>'+cwd+'</cwd>\n  <shell>'+local['shell']+'</shell>\n  <current_date>'+environment['current_date']+
              '</current_date>\n  <timezone>'+environment['timezone']+'</timezone>\n  '+environment['filesystem']+'\n</environment_context>')
    return '/bin/'+local['shell'],expected


def merge_world(existing,delta):
    assert isinstance(delta,dict) and set(delta)<=set(existing)
    for key,value in delta.items():
        assert value is not None
        if isinstance(existing[key],dict) and isinstance(value,dict):merge_world(existing[key],value)
        else:existing[key]=value


def validate(raw,session,receipt=None,previous=b''):
    assert raw.startswith(previous) and len(raw)>len(previous)
    rows=records(raw);header=rows[0]
    assert header['type']=='session_meta' and header['payload']['id']==identity(session) and header['payload']['cli_version']=='0.171.0-alpha.13'
    assert sum(row['type']=='session_meta' for row in rows)==1
    turns=[];current=None;call_ids=set();turn_ids=set();world=None
    for row in rows[1:]:
        kind=row['type'];p=row['payload']
        assert kind in {'event_msg','response_item','turn_context','world_state','token_usage_record'}
        if current and current['reasoning_event'] is not None:
            assert kind=='response_item', 'reasoning pair was interrupted'
        if current and current['reasoning_ready']:
            assert kind=='response_item' or (kind=='event_msg' and p.get('type')=='item_completed' and p.get('item',{}).get('type')=='AgentMessage'), 'reasoning model item was interrupted'
        if current and current['agent_event'] is not None:
            assert kind=='response_item' and p.get('type')=='message' and p.get('role')=='assistant', 'assistant projection was not immediately paired'
        if kind=='event_msg':
            event=p['type'];assert event in {'task_started','task_complete','item_completed','token_count','thread_settings_applied'}
            if event=='task_started':
                assert current is None or current['done']
                turn=identity(p['turn_id']);assert turn not in turn_ids and p['root_turn_id']==turn;turn_ids.add(turn)
                current={'id':turn,'calls':[],'items':{},'outputs':{},'cwd':None,'final':None,'agent_item':None,'done':False,
                         'reasoning_event':None,'reasoning_ready':False,'reasonings':[],'agent_event':None,'messages':[],'user_item':False,
                         'environment':None,'environment_changed':False,'default_shell':None};turns.append(current)
            elif event=='task_complete':
                assert current and not current['done'] and current['cwd'] and current['final']
                assert p['turn_id']==p['root_turn_id']==current['id'] and p['last_agent_message']==current['final']==current['agent_item']
                assert len(current['calls'])==len(current['outputs'])==len(current['items']) and current['calls']
                assert current['reasoning_event'] is None and not current['reasoning_ready'] and current['agent_event'] is None
                current['done']=True
            elif event=='item_completed':
                assert current and not current['done'] and p['thread_id']==session and p['turn_id']==current['id']
                item=p['item'];category=item['type']
                if category=='Reasoning':
                    assert current['cwd'] and current['final'] is None and len(current['calls'])==len(current['outputs'])
                    assert current['reasoning_event'] is None and not current['reasoning_ready']
                    assert set(item)=={'type','id','summary_text','raw_content'} and item['raw_content']==[]
                    assert isinstance(item['id'],str) and re.fullmatch(r'[A-Za-z0-9_-]{1,128}',item['id'])
                    assert item['id'] not in {entry['id'] for entry in current['reasonings']}
                    summary=item['summary_text'];assert isinstance(summary,list) and len(summary)<=2
                    assert all(isinstance(part,str) and part.strip() and len(part.encode())<=65536 for part in summary)
                    current['reasoning_event']=item
                elif category in {'CommandExecution','FileChange'}:
                    call=item['id'];assert call in {c['call_id'] for c in current['calls']} and call not in current['items'];current['items'][call]=item
                elif category=='AgentMessage':
                    assert current['cwd'] and current['user_item'] and current['final'] is None and current['agent_event'] is None
                    assert set(item) in ({'type','id','content'},{'type','id','content','phase'})
                    if 'phase' in item:assert item['phase'] in ('commentary','final_answer')
                    assert isinstance(item['id'],str) and re.fullmatch(r'[A-Za-z0-9_-]{1,128}',item['id'])
                    assert item['id'] not in {message['id'] for message in current['messages']}
                    assert len(current['calls'])==len(current['items'])==len(current['outputs'])
                    if item.get('phase')!='commentary':assert current['calls'], 'final answer projected before any completed tool'
                    assert isinstance(item['content'],list) and len(item['content'])==1
                    block=item['content'][0];assert set(block)=={'type','text'} and block['type']=='Text'
                    assert isinstance(block['text'],str) and block['text'].strip() and len(block['text'].encode())<=1<<20
                    current['agent_event']={'id':item['id'],'text':block['text'],'phase':item.get('phase')}
                else:
                    assert category=='UserMessage' and current['cwd'] and not current['user_item'] and not current['calls'] and current['final'] is None
                    current['user_item']=True
            continue
        assert current
        if kind=='turn_context':
            assert not current['done'] and current['cwd'] is None and p['turn_id']==p['root_turn_id']==current['id'] and p['model']=='gpt-5.5'
            current['cwd']=absolute(p['cwd']);assert world is not None and world['model']=='gpt-5.5'
            current['default_shell'],expected=environment_local(world['environments'],current['cwd'])
            if current['environment'] is not None:assert current['environment']==expected
            else:assert len(turns)>=2 and turns[-2]['done'] and turns[-2]['cwd']==current['cwd'] and not current['environment_changed'], 'cannot inherit changed or absent native environment'
            continue
        if kind=='world_state':
            assert not current['done'] and current['cwd'] is None and set(p)=={'full','state'} and type(p['full']) is bool and isinstance(p['state'],dict)
            if p['full']:assert world is None;world=dict(p['state'])
            else:
                assert world is not None and set(p['state'])<={'environments','host_skills'}
                merge_world(world,p['state'])
            if 'environments' in p['state']:current['environment_changed']=True
            continue
        if kind=='token_usage_record':continue
        assert not current['done']
        category=p['type']
        if current['reasoning_event'] is not None:assert category=='reasoning', 'reasoning projection missing or out of order'
        if current['reasoning_ready']:assert category in {'message','function_call','custom_tool_call'}, 'reasoning did not precede one model item'
        if category=='message':
            assert p['role'] in {'developer','user','assistant'}
            if p['role']=='assistant':
                projected=current['agent_event'];assert projected is not None and current['final'] is None
                assert set(p)<={'type','status','id','role','content','phase','internal_chat_message_metadata_passthrough'}
                assert p['id']==projected['id'] and p.get('phase')==projected['phase']
                if 'phase' in p:assert p['phase'] in ('commentary','final_answer')
                parts=p['content'];assert isinstance(parts,list) and len(parts)==1 and parts[0].get('type')=='output_text'
                assert set(parts[0])<={'type','text','annotations'} and parts[0].get('annotations',[])==[] and parts[0]['text']==projected['text']
                if 'internal_chat_message_metadata_passthrough' in p:assert p['internal_chat_message_metadata_passthrough']['turn_id']==current['id']
                if projected['phase']!='commentary':current['final']=current['agent_item']=projected['text']
                current['messages'].append(projected);current['agent_event']=None
                current['reasoning_ready']=False
            else:
                assert not current['reasoning_ready']
                if p['role']=='user':
                    for block in p['content']:
                        value=block.get('text','')
                        if value.startswith('<environment_context>'):
                            assert current['cwd'] is None and current['environment'] is None
                            current['environment']=value
        elif category=='reasoning':
            projected=current['reasoning_event'];assert projected is not None
            assert set(p)=={'type','id','summary','content','encrypted_content','internal_chat_message_metadata_passthrough'}
            assert p['id']==projected['id'] and p['summary']==[{'type':'summary_text','text':part} for part in projected['summary_text']] and p['content'] is None
            assert p['internal_chat_message_metadata_passthrough']=={'turn_id':current['id']}
            assert isinstance(p['encrypted_content'],str) and 0<len(p['encrypted_content'].encode())<=1<<20
            current['reasonings'].append({'id':p['id'],'text':'\n'.join(projected['summary_text'])})
            current['reasoning_event']=None;current['reasoning_ready']=True
        elif category in {'function_call','custom_tool_call'}:
            assert current['cwd'] and current['final'] is None and len(current['calls'])==len(current['outputs'])
            assert p['internal_chat_message_metadata_passthrough']['turn_id']==current['id']
            call=p['call_id'];assert isinstance(call,str) and call and call not in call_ids;call_ids.add(call)
            assert (category,p['name']) in {('function_call','exec_command'),('custom_tool_call','apply_patch')}
            current['calls'].append(p)
            current['reasoning_ready']=False
        else:
            assert category in {'function_call_output','custom_tool_call_output'}
            assert p['internal_chat_message_metadata_passthrough']['turn_id']==current['id']
            call=p['call_id'];assert current['calls'][-1]['call_id']==call and call not in current['outputs'];current['outputs'][call]=p
    assert current and current['done']
    for turn in turns:
        actions=[]
        for call in turn['calls']:
            cid=call['call_id'];item=turn['items'][cid];returned=turn['outputs'][cid]
            code,body=output_body(returned['output'])
            assert returned['type']==('function_call_output' if call['type']=='function_call' else 'custom_tool_call_output')
            action={'call_id':cid,'kind':'exec' if call['name']=='exec_command' else 'patch','cwd':'.','exit_code':code,'status':item['status']}
            if call['name']=='exec_command':
                args=strict_json(call['arguments']);assert isinstance(args['cmd'],str) and args['cmd']
                assert set(args)<={'cmd','login','shell','max_output_tokens','yield_time_ms','workdir'}
                shell=turn['default_shell']
                if 'shell' in args:assert args['shell']=='/bin/bash';shell=args['shell']
                login=args.get('login',True);assert type(login) is bool
                for name,limit in [('max_output_tokens',8192),('yield_time_ms',10000)]:
                    if name in args:assert type(args[name]) is int and 1<=args[name]<=limit
                if 'workdir' in args:assert args['workdir']==turn['cwd']
                assert item['type']=='CommandExecution' and len(item['command'])==3
                actual_shell=item['command'][0]
                assert actual_shell==shell or (shell=='/bin/bash' and turn['default_shell']=='/bin/bash' and actual_shell=='/usr/bin/bash'), 'unverified shell alias'
                assert item['command'][1:]==['-lc' if login else '-c',args['cmd']]
                assert urllib.parse.urlparse(item['cwd']).path==turn['cwd']
                assert item['exit_code']==code and item['aggregated_output']==body
                assert item['status']==('completed' if code==0 else 'failed')
                action['argv']=item['command']
            else:
                assert code==0 and item['type']=='FileChange' and item['status']=='completed' and item['stdout']+item['stderr']==body
                expected=re.findall(r'^\*\*\* (?:Update|Add|Delete) File: (.+)$',call['input'],re.M)
                actual=[]
                for path,change in item['changes'].items():
                    assert change.get('move_path') is None and change['type'] in {'update','add','delete'}
                    actual.append(str(PurePosixPath(absolute(path)).relative_to(turn['cwd'])))
                assert sorted(actual)==sorted(expected) and actual
                action['changes']=sorted(actual)
            action['output']={'sha256':sha(body.encode()),'size':len(body.encode())};actions.append(action)
        assert any(a['kind']=='patch' for a in actions) and actions[0]['kind']=='exec' and actions[0]['exit_code']==0
        turn['actions']=actions
    if receipt is not None:
        assert receipt['session_id']==session and receipt['turn_id']==current['id'] and receipt['native_journal_sha256']==sha(raw)
        assert receipt['native']['exit_code']==0 and receipt['native']['actions']==current['actions']
    return {'session':session,'turn_id':current['id'],'actions':current['actions'],'turns':turns,'raw':raw}
