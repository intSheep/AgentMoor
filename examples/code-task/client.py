#!/usr/bin/env python3
"""Upload a code workspace and download verified results using public HTTP only."""
import argparse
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
        self.endpoint,self.token,self.upload_token=endpoint.rstrip('/'),token,upload_token
        self.route='/v1/tasks/'+task_id
        handlers=[NoRedirect()]
        if ssl_context is not None:handlers.append(urllib.request.HTTPSHandler(context=ssl_context))
        self.opener=urllib.request.build_opener(*handlers)

    def request(self,method,path,body=None,raw=False,token=None):
        assert isinstance(path,str) and path.startswith('/v1/') and not path.startswith('//')
        data=body if raw else json.dumps(body).encode() if body is not None else None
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

    def ask(self,session,message,turn=None):
        turn=turn or str(uuid.uuid4())
        row=json.loads(self.request('PUT',self.route+'/turns/'+turn,{'session_id':session,'message':message}))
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


def main():
    parser=argparse.ArgumentParser(__doc__)
    parser.add_argument('--endpoint',required=True);parser.add_argument('--token-file',required=True,help='Submit + Read token')
    parser.add_argument('--upload-token-file',required=True,help='scoped Write + Read token; no Execute needed')
    parser.add_argument('--ca',help='public platform CA PEM; default is system trust');parser.add_argument('--task',default='code-job')
    parser.add_argument('--source-tar',required=True,help='immutable workspace-tar.v1 source; client does not execute it')
    parser.add_argument('--instruction',required=True);parser.add_argument('--input',default='')
    parser.add_argument('--follow-up',action='append',default=[],help='send in order after each successful result')
    parser.add_argument('--output-dir',required=True,help='new download directory');parser.add_argument('--timeout',type=float,default=900)
    parser.add_argument('--interval',type=float,default=1)
    args=parser.parse_args();assert args.timeout>0 and args.interval>0
    out=Path(args.output_dir);out.mkdir(mode=0o700)
    context=ssl.create_default_context(cafile=args.ca)
    client=CodeClient(args.endpoint,Path(args.token_file).read_text().strip(),args.task,context,Path(args.upload_token_file).read_text().strip())
    source=Path(args.source_tar)
    info=source.stat();assert source.is_file() and 0<info.st_size<=64<<20,'source tar exceeds workspace blob bound'
    with source.open('rb') as stream:raw=stream.read((64<<20)+1)
    after=source.stat();assert len(raw)==info.st_size and (info.st_ino,info.st_mtime_ns,info.st_size)==(after.st_ino,after.st_mtime_ns,after.st_size),'source changed or exceeds bound'
    ref=client.publish_workspace(raw)
    spec={'mode':'code-turn.v1','instruction':args.instruction,'input':args.input,'output':'delivery.tar','initial_workspace':ref}
    client.submit(spec);turn=None
    for index,message in enumerate([None]+args.follow_up):
        if message is not None:turn=client.ask(client.checkpoint()['session_id'],message)
        row=client.wait(turn,seconds=args.timeout,interval=args.interval)
        print(json.dumps(client.download_result(row,out/('round-'+str(index))),sort_keys=True),flush=True)
        if row['state']!='succeeded':return 2
    return 0


if __name__=='__main__':raise SystemExit(main())
