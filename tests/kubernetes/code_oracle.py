"""Independent data replay + frozen test oracle; project execution requires explicit guest invocation."""
import argparse
import json
import ipaddress
import socket
import os
from pathlib import Path
import re
import resource
import subprocess
import time

from code_contract import archive, canonical, manifest, pack, project, sha, strict_json


def replay(parent, modes, patch):
    """Finite standard unified patch; pure bytes, no git/config/hooks execution."""
    assert isinstance(patch,bytes) and 0 < len(patch) <= 8 << 20 and patch.endswith(b'\n')
    lines=patch.decode().splitlines(keepends=True);out=dict(parent);permissions=dict(modes);index=0;seen=set()
    while index<len(lines):
        match=re.fullmatch(r'diff --git a/([^\s]+) b/([^\s]+)\n',lines[index]);assert match and match[1]==match[2]
        name=match[1];assert re.fullmatch(r'(src|tests)/[A-Za-z0-9_]+\.py',name) and name not in seen
        seen.add(name);index+=1;old_mode=permissions.get(name);new_mode=old_mode
        while index<len(lines) and re.match(r'(new file mode |deleted file mode |old mode |new mode )',lines[index]):
            mode_line=lines[index];mode=re.fullmatch(r'(new file mode|deleted file mode|old mode|new mode) (100[0-7]{3})\n',mode_line);assert mode
            value=int(mode[2],8)&0o777
            if mode[1] in {'old mode','deleted file mode'}:assert old_mode==value
            else:new_mode=value
            index+=1
        if index==len(lines) or lines[index].startswith('diff --git '):
            assert name in out and new_mode is not None;permissions[name]=new_mode;continue
        assert lines[index]=='--- '+('a/'+name if name in out else '/dev/null')+'\n';index+=1
        assert lines[index] in ('+++ b/'+name+'\n','+++ /dev/null\n');deleted=lines[index]=='+++ /dev/null\n';index+=1
        hunk=re.fullmatch(r'@@ -(\d+),(\d+) \+(\d+),(\d+) @@\n',lines[index]);assert hunk;index+=1
        old=out.get(name,b'').decode().splitlines(keepends=True);removed=[];added=[]
        assert int(hunk[1])==(1 if old else 0) and int(hunk[3])==(1 if int(hunk[4]) else 0)
        while index<len(lines) and not lines[index].startswith('diff --git '):
            line=lines[index];assert line[0] in '-+ ', 'unsupported/binary patch control'
            if line[0] in '- ':removed.append(line[1:])
            if line[0] in '+ ':added.append(line[1:])
            index+=1
        assert len(removed)==int(hunk[2]) and len(added)==int(hunk[4]) and removed==old, 'patch parent differs'
        if deleted:
            assert not added;out.pop(name);permissions.pop(name)
        else:
            assert new_mode is not None;out[name]=''.join(added).encode();permissions[name]=new_mode
    assert seen
    return out,permissions


def verify_data(parent_raw,target_raw,delivery_raw):
    before,before_modes=archive(parent_raw);target,target_modes=archive(target_raw);delivery,_=archive(delivery_raw,max_bytes=8<<20,max_members=8)
    assert set(delivery)=={'changes.patch','tests.json','tests.stdout','tests.stderr'}
    before,target=project(before),project(target)
    before_modes={n:before_modes[n] for n in before};target_modes={n:target_modes[n] for n in target}
    actual,modes=replay(before,before_modes,delivery['changes.patch'])
    assert actual==target and modes==target_modes, 'patch replay does not produce exact delivered project'
    assert any(before.get(n)!=raw for n,raw in target.items() if n.startswith('src/')), 'source was not actually edited'
    for name,raw in before.items():
        if name.startswith('tests/'):assert actual.get(name)==raw and modes[name]==before_modes[name], 'frozen parent tests altered'
    return before,target,target_modes,delivery



def denied_network(targets):
    assert isinstance(targets,list) and len(targets)==3 and [row['name'] for row in targets]==['gateway','api','kubernetes']
    rows=[]
    for target in targets:
        assert set(target)=={'name','ip','port'} and ipaddress.ip_address(target['ip']).version==4
        assert type(target['port']) is int and target['port']=={'gateway':7443,'api':7401,'kubernetes':443}[target['name']]
        row={**target,'reachable':False,'timeout':False}
        try:
            with socket.socket(socket.AF_INET,socket.SOCK_STREAM) as connection:
                connection.settimeout(1);connection.connect((target['ip'],target['port']));row['reachable']=True
        except TimeoutError:row['timeout']=True
        except OSError as error:row['error_type']=type(error).__name__
        rows.append(row);print('CODE_ORACLE_NETWORK '+json.dumps(row,sort_keys=True),flush=True)
    assert all(row['reachable'] is False and row['timeout'] is True for row in rows),'oracle deny-all was reachable or inconclusive'
    return rows


def guest_run(input_dir,work):
    """Called only by the trusted oracle Pod template, never by host unit tests."""
    assert os.environ.get('AGENTMOOR_CODE_ORACLE_GUEST')=='1'
    resource.setrlimit(resource.RLIMIT_NPROC,(64,64))
    print('CODE_ORACLE_READY',flush=True)
    deadline=time.monotonic()+90
    while not (work/'release').is_file():
        assert time.monotonic()<deadline, 'oracle observer did not release execution';time.sleep(.1)
    network=denied_network(strict_json((input_dir/'network.json').read_bytes()))
    parent=(input_dir/'parent.tar').read_bytes();target=(input_dir/'target.tar').read_bytes();delivery=(input_dir/'delivery.tar').read_bytes()
    before,files,modes,slots=verify_data(parent,target,delivery);case=strict_json((input_dir/'case.json').read_bytes())
    assert set(case)=={'module','function','stage','extra'} and re.fullmatch('money_[0-9a-f]+',case['module']) and re.fullmatch('total_[0-9a-f]+',case['function'])
    assert type(case['stage']) is int and 0<=case['stage']<=3
    assert isinstance(case['extra'],list) and len(case['extra'])==3 and all(type(v) is int and abs(v)<=1000000 for v in case['extra'])
    destination=work/'project';destination.mkdir()
    for name,raw in files.items():
        path=destination/name;path.parent.mkdir(parents=True,exist_ok=True);path.write_bytes(raw);path.chmod(modes[name])
    checks=[f"self.assertEqual(fn({case['extra']!r}),{sum(case['extra'])!r})",'self.assertEqual(fn([]),0)']
    if case['stage']>=1:checks+=['self.assertEqual(fn(None),0)']
    if case['stage']>=2:checks+=['self.assertEqual(fn(["11","-4"]),7)']
    if case['stage']>=3:checks+=['self.assertEqual(fn([None,"-13",20]),7)']
    # The assertion recipe is image-fixed; its case data is a separate readonly
    # ConfigMap. Neither comes from the Agent summary. Identifiers are strict.
    external=("import sys,unittest\nfrom pathlib import Path\nsys.path.insert(0,str(Path(__file__).resolve().parents[1]/'src'))\n"
              f"from {case['module']} import {case['function']} as fn\nclass External(unittest.TestCase):\n    def test_external(self):\n"
              +''.join('        '+line+'\n' for line in checks))
    (destination/'tests/test_external_oracle.py').write_text(external)
    done=subprocess.run(['/usr/local/bin/python3','-I','-B','-m','unittest','discover','-s','tests','-v'],cwd=destination,
                        env={'PATH':'/usr/local/bin:/usr/bin:/bin'},capture_output=True,timeout=30)
    assert len(done.stdout)+len(done.stderr)<=1<<20
    receipt={'schema':'agentmoor.code-oracle.v1','stage':case['stage'],'patch_sha256':sha(slots['changes.patch']),
             'network':network,'parent_project_sha256':sha(canonical({n:sha(v) for n,v in before.items()})),
             'result_manifest':manifest(files,modes),'original_tests_unchanged':True,'exit_code':done.returncode,
             'stdout':{'sha256':sha(done.stdout),'size':len(done.stdout)},'stderr':{'sha256':sha(done.stderr),'size':len(done.stderr)}}
    print('CODE_ORACLE_RESULT '+json.dumps(receipt,sort_keys=True),flush=True)
    assert done.returncode==0, 'independent frozen oracle tests failed'


if __name__=='__main__':
    parser=argparse.ArgumentParser(__doc__);parser.add_argument('--input',type=Path,required=True);parser.add_argument('--work',type=Path,required=True)
    args=parser.parse_args();guest_run(args.input,args.work)
