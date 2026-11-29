#!/usr/bin/env python3
"""Image-fixed Codex task counter; metadata lives outside the customer project."""
import json
import os
from pathlib import Path
import resource
import socket
import stat
import subprocess
import sys
import time
import uuid

from code_capture import CaptureStore,MAX_FILE,directory_fd,member,read_regular

COUNTER=Path('/run/guest/run/controller/.agentmoor-code-native-count.json')
DEBUG=Path('/run/guest/run/controller/.agentmoor-code-debug')
NATIVE='/usr/local/bin/codex'
MAX_ENTRIES=256


def snapshot_sessions(home,store):
    """Copy bounded original JSONL bytes only; never follow or parse a source."""
    source=Path(home)/'sessions'
    entries=[];copied=[];complete=False

    def metadata(name,info):
        kind=('directory' if stat.S_ISDIR(info.st_mode) else 'regular' if stat.S_ISREG(info.st_mode)
              else 'symlink' if stat.S_ISLNK(info.st_mode) else 'control')
        return {'name':name,'type':kind,'size':info.st_size,'mode':stat.S_IMODE(info.st_mode),
                'ino':info.st_ino,'device':info.st_dev,'mtime_ns':info.st_mtime_ns}

    def inventory():
        rows=[]
        def walk(fd,prefix,depth):
            if depth>16:raise ValueError('session-directory-depth')
            for name in sorted(os.listdir(fd)):
                if len(rows)>=MAX_ENTRIES:raise ValueError('session-entry-bound')
                relative=prefix+name;member(relative);info=os.stat(name,dir_fd=fd,follow_symlinks=False)
                row=metadata(relative,info);rows.append(row)
                if row['type']=='directory':
                    child=os.open(name,os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW,dir_fd=fd)
                    try:
                        if metadata(relative,os.fstat(child))!=row:raise ValueError('session-directory-changed')
                        walk(child,relative+'/',depth+1)
                    finally:os.close(child)
                elif row['type']!='regular':raise ValueError('session-symlink-or-control')
        fd=directory_fd(source)
        try:
            root=metadata('.',os.fstat(fd));walk(fd,'',0)
            if metadata('.',os.fstat(fd))!=root:raise ValueError('session-root-changed')
        finally:os.close(fd)
        return {'root':root,'entries':rows}

    try:
        before=inventory();entries=before['entries']
        for info in entries:
            relative=info['name']
            if info['type']=='regular' and relative.endswith('.jsonl'):
                raw=read_regular(source,relative,MAX_FILE)
                if len(raw)!=info['size']:raise ValueError('session-source-changed')
                target='sessions/'+relative;row=store.put(target,raw)
                copied.append({'source':relative,'capture':target,'size':row['size'],'sha256':row['sha256']})
        if inventory()!=before:raise ValueError('session-inventory-changed')
        complete=True
    except Exception as error:
        try:store.fail('native-source-inventory',type(error).__name__)
        except Exception:pass
        raise
    finally:
        store.put_json('session-tree.json',{'schema':'agentmoor.code-native-session-tree.v1',
            'root':str(source),'complete':complete,'entry_count':len(entries),'entries':entries,
            'jsonl_count':len(copied),'jsonl_bytes':sum(row['size'] for row in copied),'copied':copied})


def retain_debug(exit_code):
    store=None
    try:
        store=CaptureStore(DEBUG)
        store.put_json('native-exit.json',{'schema':'agentmoor.code-native-exit.v1','exit_code':exit_code})
        snapshot_sessions(os.environ['CODEX_HOME'],store)
    except Exception as error:
        if store is not None:
            try:store.fail('native-session-capture',type(error).__name__)
            except Exception:pass
        print('CODE_NATIVE_CAPTURE_FAILED '+type(error).__name__,file=sys.stderr,flush=True)
    finally:
        if store is not None:
            try:store.finish()
            except Exception as error:print('CODE_NATIVE_CAPTURE_FAILED '+type(error).__name__,file=sys.stderr,flush=True)


def main():
    if sys.argv[1:2]!=['exec']:
        os.execv(NATIVE,['codex',*sys.argv[1:]])
    path=COUNTER
    assert path.parent.is_dir(), 'trusted guest controller directory missing'
    pod=socket.gethostname();previous=json.loads(path.read_bytes()) if path.exists() else {}
    record={'pod':pod,'nonce':str(uuid.uuid4()),'count':1,'rlimit_nproc':list(resource.getrlimit(resource.RLIMIT_NPROC)),
            'forbidden_environment_present':[name for name in ('AGENTMOOR_TOKEN_FILE','AGENTMOOR_POSTGRES_DSN','AWS_ACCESS_KEY_ID','AWS_SECRET_ACCESS_KEY') if name in os.environ]}
    if previous.get('pod')==pod:record['count']+=previous['count']
    path.write_text(json.dumps(record)+'\n');path.chmod(0o600);time.sleep(3)
    # Exactly one native task process, unchanged cwd/env/stdio and process group.
    # No session parsing, rewriting, command retry or cancellation emulation.
    child=subprocess.Popen(['codex',*sys.argv[1:]],executable=NATIVE)
    exit_code=child.wait()
    retain_debug(exit_code)
    time.sleep(3)
    if exit_code<0:
        os.kill(os.getpid(),-exit_code)
        return 128-exit_code
    return exit_code


if __name__=='__main__':
    raise SystemExit(main())
