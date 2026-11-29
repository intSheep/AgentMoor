"""Bounded private diagnostic bytes only; never execute or interpret captured content."""
import argparse
import base64
import hashlib
import json
import math
import os
import re
from pathlib import Path,PurePosixPath
import stat
import threading
import uuid

MAX_FILE=8<<20
MAX_TOTAL=64<<20
MAX_FILES=512
MAX_META=1<<20
MANIFEST='.capture-manifest.json'


class CaptureError(ValueError):pass


def require(ok,code):
    if not ok:raise CaptureError(code)


def sha(raw):return hashlib.sha256(raw).hexdigest()


def member(name):
    require(isinstance(name,str) and 0<len(name.encode())<=512,'invalid-name')
    p=PurePosixPath(name)
    require(not p.is_absolute() and str(p)==name and name!='.' and '..' not in p.parts and len(p.parts)<=16
            and not any(c in name for c in '\\:\x00\r\n'),'invalid-name')
    return p.parts


def directory_fd(root):
    p=Path(root)
    require(p.is_absolute() and str(p)==str(root) and '..' not in p.parts,'invalid-root')
    fd=os.open('/',os.O_RDONLY|os.O_DIRECTORY)
    try:
        for part in p.parts[1:]:
            next_fd=os.open(part,os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW,dir_fd=fd);os.close(fd);fd=next_fd
        return fd
    except BaseException:os.close(fd);raise


def read_regular(root,name,limit=MAX_FILE):
    parts=member(name);fd=directory_fd(root)
    try:
        for part in parts[:-1]:
            next_fd=os.open(part,os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW,dir_fd=fd);os.close(fd);fd=next_fd
        file_fd=os.open(parts[-1],os.O_RDONLY|os.O_NOFOLLOW|os.O_NONBLOCK,dir_fd=fd)
        with os.fdopen(file_fd,'rb') as stream:
            before=os.fstat(stream.fileno());require(stat.S_ISREG(before.st_mode) and 0<=before.st_size<=limit,'file-bound-or-type')
            raw=stream.read(limit+1);after=os.fstat(stream.fileno())
        require(len(raw)==before.st_size and (before.st_ino,before.st_size,before.st_mtime_ns)==(after.st_ino,after.st_size,after.st_mtime_ns),'file-changed')
        return raw
    finally:os.close(fd)


def list_regular(root):
    """Read names using directory descriptors; symlinks/control types fail closed."""
    result=[];visited=0
    def walk(fd,prefix,depth):
        nonlocal visited
        require(depth<=16,'directory-depth')
        for name in sorted(os.listdir(fd)):
            visited+=1;require(visited<=MAX_FILES*2,'entry-count');relative=prefix+name;member(relative)
            info=os.stat(name,dir_fd=fd,follow_symlinks=False)
            if stat.S_ISDIR(info.st_mode):
                child=os.open(name,os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW,dir_fd=fd)
                try:walk(child,relative+'/',depth+1)
                finally:os.close(child)
            else:
                require(stat.S_ISREG(info.st_mode),'source-symlink-or-control')
                result.append(relative);require(len(result)<=MAX_FILES,'file-count')
    fd=directory_fd(root)
    try:walk(fd,'',0)
    finally:os.close(fd)
    return result


def strict_json(raw):
    def unique(pairs):
        out={}
        for key,value in pairs:require(key not in out,'duplicate-json-key');out[key]=value
        return out
    def finite(text):
        value=float(text);require(math.isfinite(value),'nonfinite-json');return value
    return json.loads(raw,object_pairs_hook=unique,parse_float=finite,parse_constant=lambda _:(_ for _ in ()).throw(CaptureError('nonfinite-json')))


def checked_manifest(m):
    require(isinstance(m,dict) and set(m)=={'schema','generation','state','complete','limits','errors','files'}
            and m['schema']=='agentmoor.code-private-capture.v1','unknown-manifest')
    require(type(m['generation']) is int and m['generation']>=0 and m['state'] in ('open','finished')
            and type(m['complete']) is bool,'invalid-manifest-state')
    require(m['limits']=={'max_file':MAX_FILE,'max_total':MAX_TOTAL,'max_files':MAX_FILES},'changed-limits')
    require(isinstance(m['errors'],list) and len(m['errors'])<=32,'invalid-errors')
    for error in m['errors']:
        require(isinstance(error,dict) and set(error)=={'stage','type'},'invalid-errors')
        require(isinstance(error['stage'],str) and isinstance(error['type'],str) and 0<len(error['stage'])<=64 and 0<len(error['type'])<=64
                and error['stage'].replace('-','').isalnum() and error['type'].replace('_','').isalnum(),'invalid-error-label')
    require(m['complete'] is (not m['errors']),'inconsistent-complete')
    require(isinstance(m['files'],list) and len(m['files'])<MAX_FILES,'manifest-file-count')
    names=set();total=0
    for row in m['files']:
        require(isinstance(row,dict) and set(row)=={'name','size','sha256'},'unknown-file-fields')
        parts=member(row['name']);require(MANIFEST not in parts and row['name'] not in names,'reserved-or-duplicate-file');names.add(row['name'])
        require(type(row['size']) is int and 0<=row['size']<=MAX_FILE and isinstance(row['sha256'],str) and re.fullmatch('[a-f0-9]{64}',row['sha256']),'manifest-file-bound')
        total+=row['size'];require(total<=MAX_TOTAL-MAX_META,'manifest-total-bound')
    return m


class CaptureStore:
    def __init__(self,root):
        self.root=Path(root);require(self.root.is_absolute() and not self.root.exists(),'new-root-required')
        parent=directory_fd(self.root.parent)
        try:os.mkdir(self.root.name,0o700,dir_fd=parent)
        finally:os.close(parent)
        self.lock=threading.RLock();self.files={};self.errors=[];self.state='open';self.generation=0;self._manifest()

    def _bytes(self):
        return (json.dumps({'schema':'agentmoor.code-private-capture.v1','generation':self.generation,'state':self.state,'complete':not self.errors,
                'limits':{'max_file':MAX_FILE,'max_total':MAX_TOTAL,'max_files':MAX_FILES},'errors':self.errors,
                'files':[self.files[n] for n in sorted(self.files)]},sort_keys=True,separators=(',',':'))+'\n').encode()

    def _manifest(self):
        raw=self._bytes();require(len(raw)<=MAX_META,'manifest-bound');fd=directory_fd(self.root);temporary='.manifest-'+uuid.uuid4().hex
        try:
            file_fd=os.open(temporary,os.O_WRONLY|os.O_CREAT|os.O_EXCL|os.O_NOFOLLOW,0o600,dir_fd=fd)
            with os.fdopen(file_fd,'wb') as stream:stream.write(raw);stream.flush();os.fsync(stream.fileno())
            os.replace(temporary,MANIFEST,src_dir_fd=fd,dst_dir_fd=fd);os.fsync(fd)
        finally:os.close(fd)

    def put(self,name,raw):
        parts=member(name);require(MANIFEST not in parts and isinstance(raw,bytes),'invalid-data')
        with self.lock:
            require(self.state=='open','capture-finished')
            try:
                require(len(raw)<=MAX_FILE,'file-bound');row={'name':name,'size':len(raw),'sha256':sha(raw)}
                if name in self.files:
                    require(self.files[name]==row and read_regular(self.root,name)==raw,'existing-data-conflict');return row
                require(len(self.files)<MAX_FILES-1 and sum(v['size'] for v in self.files.values())+len(raw)<=MAX_TOTAL-MAX_META,'capture-total-or-count-bound')
                fd=directory_fd(self.root)
                try:
                    for part in parts[:-1]:
                        try:os.mkdir(part,0o700,dir_fd=fd)
                        except FileExistsError:pass
                        next_fd=os.open(part,os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW,dir_fd=fd);os.close(fd);fd=next_fd
                    file_fd=os.open(parts[-1],os.O_WRONLY|os.O_CREAT|os.O_EXCL|os.O_NOFOLLOW,0o600,dir_fd=fd)
                    with os.fdopen(file_fd,'wb') as stream:stream.write(raw);stream.flush();os.fsync(stream.fileno())
                finally:os.close(fd)
                self.files[name]=row;self.generation+=1;self._manifest();return row
            except Exception as error:
                self.fail('capture-write',type(error).__name__);raise

    def put_json(self,name,value):return self.put(name,(json.dumps(value,sort_keys=True,separators=(',',':'))+'\n').encode())

    def fail(self,stage,kind):
        with self.lock:
            require(self.state=='open','capture-finished')
            require(0<len(stage)<=64 and 0<len(kind)<=64 and stage.replace('-','').isalnum() and kind.replace('_','').isalnum(),'invalid-error-label')
            if len(self.errors)<32:self.errors.append({'stage':stage,'type':kind})
            self.generation+=1;self._manifest()

    def finish(self,state='finished'):
        with self.lock:
            require(state=='finished','invalid-state');self.state=state;self.generation+=1;self._manifest()

    def summary(self):
        with self.lock:
            manifest=read_regular(self.root,MANIFEST,MAX_META)
            return {'schema':'agentmoor.code-private-capture.v1','complete':not self.errors,'state':self.state,
                    'files':[self.files[n] for n in sorted(self.files)],'errors':list(self.errors),
                    'manifest':{'name':MANIFEST,'size':len(manifest),'sha256':sha(manifest)}}


def export_root(root,require_finished=False):
    raw=read_regular(root,MANIFEST,MAX_META);m=checked_manifest(strict_json(raw))
    require(set(m)=={'schema','generation','state','complete','limits','errors','files'} and m['schema']=='agentmoor.code-private-capture.v1','unknown-manifest')
    require(m['limits']=={'max_file':MAX_FILE,'max_total':MAX_TOTAL,'max_files':MAX_FILES},'changed-limits')
    require(m['state'] in ('open','finished') and type(m['complete']) is bool,'invalid-manifest-state')
    if require_finished and m['state']!='finished':return {'ready':False}
    rows=m['files'];require(isinstance(rows,list) and len(rows)<MAX_FILES,'manifest-file-count');names=set();total=0;files=[]
    for row in rows:
        require(set(row)=={'name','size','sha256'} and row['name'] not in names,'unknown-or-duplicate-file');member(row['name']);names.add(row['name'])
        require(type(row['size']) is int and 0<=row['size']<=MAX_FILE,'manifest-file-bound');total+=row['size'];require(total<=MAX_TOTAL-MAX_META,'manifest-total-bound')
        payload=read_regular(root,row['name']);require(len(payload)==row['size'] and sha(payload)==row['sha256'],'capture-file-mismatch')
        files.append({**row,'base64':base64.b64encode(payload).decode()})
    require(set(list_regular(root))==names|{MANIFEST},'unknown-private-member')
    require(read_regular(root,MANIFEST,MAX_META)==raw,'capture-changed-during-export')
    return {'ready':True,'manifest':m,'files':files}


def import_export(store,prefix,value):
    member(prefix);require(value.get('ready') is True and set(value)=={'ready','manifest','files'},'export-not-ready')
    m=checked_manifest(value['manifest']);require(m['limits']=={'max_file':MAX_FILE,'max_total':MAX_TOTAL,'max_files':MAX_FILES},'export-limits')
    require(set(m)=={'schema','generation','state','complete','limits','errors','files'} and type(m['complete']) is bool
            and m['schema']=='agentmoor.code-private-capture.v1' and m['state'] in ('open','finished')
            and isinstance(value['files'],list) and len(value['files'])<MAX_FILES,'export-schema')
    source_rows=m['files'];require(isinstance(source_rows,list) and len(source_rows)==len(value['files']),'export-file-count')
    total=0;seen=set()
    for expected,row in zip(source_rows,value['files']):
        require(set(expected)=={'name','size','sha256'} and row['name'] not in seen,'export-duplicate-or-fields');seen.add(row['name'])
        require(set(row)=={'name','size','sha256','base64'} and {k:row[k] for k in expected}==expected,'export-file-identity')
        member(row['name']);require(type(row['size']) is int and 0<=row['size']<=MAX_FILE,'export-file-bound')
        require(isinstance(row['base64'],str) and len(row['base64'])<=((MAX_FILE+2)//3)*4,'export-base64-bound')
        payload=base64.b64decode(row['base64'],validate=True);require(len(payload)==row['size'] and sha(payload)==row['sha256'],'export-sha')
        total+=len(payload);require(total<=MAX_TOTAL-MAX_META,'export-total-bound');store.put(prefix+'/'+row['name'],payload)
    store.put_json(prefix+'/source-capture-manifest.json',m)
    if m['complete'] is not True:store.fail('source-capture-incomplete','CaptureError')


if __name__=='__main__':
    parser=argparse.ArgumentParser(__doc__);parser.add_argument('--export-root',required=True);parser.add_argument('--require-finished',action='store_true');args=parser.parse_args()
    print(json.dumps(export_root(args.export_root,args.require_finished),separators=(',',':')))
