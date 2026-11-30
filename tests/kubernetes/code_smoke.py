"""Independent Codex code workflow; existing report fixtures are unchanged."""
import argparse
import base64
import importlib.util
import json
import os
from pathlib import Path
import re
import secrets
import shlex
import ssl
import subprocess
import sys
import tempfile
import threading
import time

from gvisor_probe import require
from gvisor_security_probe import SecurityProbe,GUEST_NS,CONTROL_NS,GATEWAY_LABEL,network_policy
from sandbox_controller_smoke import redact_pod,safe_evidence
from sandbox_provider_smoke import ProviderSmoke,ROOT,now,sha,strip_private
from contract import forward
sys.path.insert(0,str(ROOT/'tests'))
from code_contract import CodeClient,pack,strict_json
from codex_code_journal import validate as validate_journal
from code_capture import CaptureStore,import_export,MAX_TOTAL

CODE_FILES=['tests/code_contract.py','examples/code-task/client.py','examples/code-task/configure.py','examples/client_state.py',
    'tests/kubernetes/code_smoke.py','tests/kubernetes/code_model.py','tests/kubernetes/code_native.py',
    'tests/kubernetes/code_oracle.py','tests/kubernetes/codex_code_journal.py','tests/kubernetes/code_capture.py','tests/kubernetes/code_workflow_test.py',
    'tests/kubernetes/Dockerfile.code','tests/kubernetes/install_native.py','tests/kubernetes/install_assets.py','Makefile','.dockerignore']
COUNTER='/run/guest/run/controller/.agentmoor-code-native-count.json'
NATIVE_DEBUG='/run/guest/run/controller/.agentmoor-code-debug'
MODEL_DEBUG='/tmp/code-model-debug'


def public_code_config():
    spec=importlib.util.spec_from_file_location('agentmoor_public_code_config',ROOT/'examples/code-task/configure.py')
    module=importlib.util.module_from_spec(spec);spec.loader.exec_module(module)
    return module.code_config()


def output_path(path):
    require(path.is_absolute() and not path.is_symlink(),'code output must be an absolute new file')
    path=path.resolve(strict=False)  # Deployer-selected output only; never customer/native assets.
    require(path.parent.is_dir() and not path.exists(),'code output parent must exist and output must be new')
    return path


def code_copy_sources(ignore_text=None):
    """Finite audit for this repository's reviewed Docker ignore rules."""
    rules=[line.strip() for line in (ignore_text if ignore_text is not None else (ROOT/'.dockerignore').read_text()).splitlines()
           if line.strip() and not line.lstrip().startswith('#')]
    require(rules and rules[0]=='**','code Docker context must retain its default exclusion')
    def included(path):
        allowed=False
        for rule in rules:
            permit=rule.startswith('!');pattern=rule[1:] if permit else rule
            if pattern=='**':match=True
            elif pattern=='**/*_test.go':match=Path(path).name.endswith('_test.go')
            elif pattern in ('cmd/**','internal/**'):match=path.startswith(pattern[:-2])
            elif pattern=='tests/kubernetes/*.py':match=Path(path).parent.as_posix()=='tests/kubernetes' and path.endswith('.py')
            else:
                require(not any(c in pattern for c in '*?[]'),'review new Docker ignore pattern before code acceptance')
                match=path==pattern
            if match:allowed=permit
        return allowed
    sources=[]
    for line in (ROOT/'tests/kubernetes/Dockerfile.code').read_text().splitlines():
        words=shlex.split(line)
        if not words or words[0]!='COPY' or words[1].startswith('--from='):continue
        for source in words[1:-1]:
            require(not source.startswith(('/', '--')) and '..' not in Path(source).parts,'unexpected code COPY input')
            require((ROOT/source).exists(),'code COPY input missing: '+source)
            paths=[source]+[p.as_posix() for p in Path(source).parents if p.as_posix()!='.']
            require(all(included(path) for path in paths),'code COPY source excluded by .dockerignore: '+source)
            sources.append(source)
    require(all(name in sources for name in ('tests/code_contract.py','examples/code-task/client.py','examples/client_state.py')),'code Dockerfile omitted public client/contract/state helper')
    return sources


class CodeSmoke(ProviderSmoke):
    def __init__(self,probe,private_capture=None):
        super().__init__(probe)
        self.counters,self.used,self.oracles={},{},[]
        self.private_capture=private_capture;self.captured_native=set()
        self.result['scope']='production isolated Codex code workflow / synthetic Python / independent gVisor oracle; not live model or arbitrary correctness certification'
        self.result['public_code_config']={'path':'examples/code-task/configure.py','sha256':sha((ROOT/'examples/code-task/configure.py').read_bytes()),'code':public_code_config(),'full_public_deployment_recipe_executed':False}

    def build(self):
        self.stage('build_fixed_codex_code_image_public_dependencies')
        require(not self.p.run('git','-C',ROOT,'status','--short','--','cmd','internal','sdk','go.mod','go.sum','examples/code-task',*CODE_FILES).strip(),'commit code implementation/fixtures before acceptance')
        self.result['source_commit']=self.p.run('git','-C',ROOT,'rev-parse','HEAD').strip()
        self.result['source_trees']={name:self.p.run('git','-C',ROOT,'rev-parse','HEAD:'+name).strip() for name in ('cmd','internal','sdk','examples/code-task')}
        self.result['source_tree_sha256']={name:sha(self.p.run('git','-C',ROOT,'ls-tree','-r','HEAD',name).encode()) for name in ('cmd','internal','sdk','examples/code-task')}
        self.result['fixture_sha256']={name:sha((ROOT/name).read_bytes()) for name in CODE_FILES}
        self.result['docker_context_copy_sources']=code_copy_sources()
        private=self.p.directory/'provider-private';require(private.is_dir(),'TLS setup must precede build')
        build_log=self.p.directory/'provider-image-build.log'
        context=self.p.directory/'code-public-build';context.mkdir()
        (context/'ca.crt').write_bytes(self.ca.read_bytes())
        (context/'Dockerfile').write_text('FROM '+self.base_image+'\nUSER 0:0\nCOPY ca.crt /usr/local/share/ca-certificates/agentmoor-provider.crt\nCOPY ca.crt /etc/agentmoor/gateway-ca.pem\nRUN update-ca-certificates\nUSER 65532:65532\n')
        with build_log.open('w') as output:
            try:
                subprocess.run(['docker','build','-f',str(ROOT/'tests/kubernetes/Dockerfile.code'),'--build-arg','AGENT=codex','-t',self.base_image,str(ROOT)],stdout=output,stderr=subprocess.STDOUT,check=True,timeout=900)
                subprocess.run(['docker','build','-t',self.image,str(context)],stdout=output,stderr=subprocess.STDOUT,check=True,timeout=900)
            finally:
                output.flush();self.result['build_log_sha256']=sha(build_log.read_bytes());self.result['build_log_tail']=build_log.read_text(errors='replace')[-16384:]
        self.result['docker_image_id']=json.loads(self.p.run('docker','image','inspect',self.image))[0]['Id']
        self.p.run('kind','load','docker-image',self.image,'--name',self.p.cluster,timeout=180)
        reference='docker.io/library/'+self.image
        row,=[line.split() for line in self.p.node_run('ctr','-n','k8s.io','images','list').splitlines() if line.split() and line.split()[0]==reference]
        require(re.fullmatch('sha256:[0-9a-f]{64}',row[2]),'actual manifest digest missing')
        self.pinned_image='docker.io/library/agentmoor-provider@'+row[2]
        self.p.node_run('ctr','-n','k8s.io','images','tag',reference,self.pinned_image)
        self.result['guest_image']=self.pinned_image
        self.binary=self.p.directory/'agentmoor';self.p.run('go','build','-o',self.binary,'./cmd/agentmoor',timeout=180)
        self.platform=private/'platform';self.p.run(self.binary,'init','--data',self.platform)

    def configure(self):
        self.stage("configure_restricted_guest_and_trusted_services")
        self.apply({"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": GUEST_NS,
                    "labels": {"pod-security.kubernetes.io/enforce": "restricted", "pod-security.kubernetes.io/enforce-version": "v1.35"}}},
            network_policy(),
            {"apiVersion": "scheduling.k8s.io/v1", "kind": "PriorityClass", "metadata": {"name": "agentmoor-sandbox"}, "value": 0, "globalDefault": False, "preemptionPolicy": "Never"},
            {"apiVersion": "v1", "kind": "ServiceAccount", "metadata": {"name": "sandbox-controller", "namespace": CONTROL_NS}},
            {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role", "metadata": {"name": "sandbox-controller", "namespace": GUEST_NS}, "rules": [{"apiGroups": [""], "resources": ["pods"], "verbs": ["get", "create", "delete", "patch"]}]},
            {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding", "metadata": {"name": "sandbox-controller", "namespace": GUEST_NS}, "roleRef": {"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "sandbox-controller"}, "subjects": [{"kind": "ServiceAccount", "name": "sandbox-controller", "namespace": CONTROL_NS}]},
            {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role", "metadata": {"name": "turn-jobs", "namespace": CONTROL_NS}, "rules": [{"apiGroups": ["batch"], "resources": ["jobs"], "verbs": ["get", "create"]}]},
            {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding", "metadata": {"name": "turn-jobs", "namespace": CONTROL_NS}, "roleRef": {"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "turn-jobs"}, "subjects": [{"kind": "ServiceAccount", "name": "sandbox-controller", "namespace": CONTROL_NS}]})
        # All memory/swap changes remain on this one proven-owned Docker node.
        owned = json.loads(self.p.run("docker", "inspect", self.p.node))[0]
        require(owned["Config"]["Labels"].get("io.x-k8s.kind.cluster") == self.p.cluster, "memory target is not owned")
        self.p.run("docker", "update", "--memory", str(4 << 30), "--memory-swap", str(4 << 30), self.p.node)
        self.result["node_memory"] = {name: self.p.node_run("cat", "/sys/fs/cgroup/" + name).strip() for name in ("memory.max", "memory.swap.max")}
        require(self.result["node_memory"] == {"memory.max": str(4 << 30), "memory.swap.max": "0"}, "node swap was not denied")
        self.result["actual_containerd"] = self.p.node_run("containerd", "--version").strip()
        self.result["containerd_service_exec_start"] = self.p.node_run("systemctl", "show", "containerd", "-p", "ExecStart").strip()
        self.secret("provider-tls", {"cert.pem": self.cert, "key.pem": self.key, "ca.pem": self.ca})
        self.secret("provider-model-auth", {"key": self.model_key})
        self.secret("provider-signing", {"signing.key": self.platform / "signing.key"})
        self.apply({"apiVersion": "v1", "kind": "Service", "metadata": {"name": "agentmoor", "namespace": CONTROL_NS}, "spec": {"selector": GATEWAY_LABEL, "ports": [{"name": "api", "port": 7401}, {"name": "gateway", "port": 7443}]}},
                   {"apiVersion": "v1", "kind": "Service", "metadata": {"name": "model", "namespace": CONTROL_NS}, "spec": {"selector": {"app": "provider-model"}, "ports": [{"port": 8443}]}})
        service = json.loads(self.kube("get", "service", "agentmoor", "-o", "json"))
        self.gateway_ip = service["spec"]["clusterIP"]
        self.kube_ip = json.loads(self.kube("get", "service", "kubernetes", "-o", "json", namespace="default"))["spec"]["clusterIP"]
        self.scopes, allocations, jobs = {}, [], []
        for scenario in ("code",):
            scope = {"tenant": "saas", "project": "code", "runtime": scenario + "-job", "adapter": self.adapter_id}
            self.scopes[scenario] = scope
            config = {"scope": scope, "endpoint": "https://" + self.origin + ":7401", "workspace": "/run/task/work", "state_dir": "/run/task/state", "artifacts": "out", "execution_policy": "untrusted-isolated.v1", "isolated_provider": "kubernetes-gvisor.v1"}
            self.configmap(scenario + "-worker", {"worker.json": json.dumps(config)})
            credential = self.p.directory / (scenario + "-execute-token")
            credential.write_text(self.token(scope, "--execute"))
            credential.chmod(0o600)
            self.secret(scenario + "-execute", {"token": credential})
            jobs.append({"scope": scope, "pod_spec": self.worker_spec(scenario)})
            allocations.append({"execution": {"scope": scope, "namespace": GUEST_NS, "image": self.pinned_image,
                "runtime_class": "agentmoor-gvisor", "gateway_url": "https://" + self.origin + ":7443", "gateway_ip": self.gateway_ip,
                "gateway_ca_path": "/etc/agentmoor/gateway-ca.pem", "runtime_executable": "/opt/test/code_native.py", "model": "gpt-5.5", "code": public_code_config(),
                "file_tool": "",
                "filesystem_class": "gvisor-overlay2-memory.v1", "cpu_millis": 1000, "memory_mib": 1024, "workspace_mib": 512, "temp_mib": 128},
                "model": {"upstream_url": "https://" + self.model_origin + ":8443" + "/v1/responses", "api_key_file": "/model-auth/key", "ca_file": "/tls/ca.pem", "max_requests": 32, "max_input_bytes": 8388608, "max_output_bytes": 8388608, "per_request_output_bytes": 524288, "concurrency": 1, "max_output_tokens": 2048}})
        self.configmap("provider-config", {"sandbox.json": json.dumps({"version": "sandbox-deployment.v1", "network_policy": "gateway-only.v1", "gateway_listen": "0.0.0.0:7443", "kubernetes": {}, "profiles": allocations}), "profiles.json": json.dumps(jobs)})
        security = {"runAsNonRoot": True, "runAsUser": 65532, "runAsGroup": 65532, "fsGroup": 65532}
        self.apply({"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "provider-model", "namespace": CONTROL_NS, "labels": {"app": "provider-model"}}, "spec": {"automountServiceAccountToken": False, "restartPolicy": "Never", "securityContext": security,
            "containers": [{"name": "model", "image": self.image, "imagePullPolicy": "Never", "command": ["python3", "/opt/test/code_model.py", "--tls-cert", "/model-tls/cert.pem", "--tls-key", "/model-tls/key.pem", "--upstream-key-file", "/model-auth/key", "--capture-dir", MODEL_DEBUG], "resources": {"limits": {"memory": "256Mi", "cpu": "500m"}}, "volumeMounts": [{"name": "tls", "mountPath": "/model-tls", "readOnly": True}, {"name": "auth", "mountPath": "/model-auth", "readOnly": True}]}], "volumes": [{"name": "tls", "secret": {"secretName": "provider-tls"}}, {"name": "auth", "secret": {"secretName": "provider-model-auth"}}]}})
        mounts = [{"name": n, "mountPath": p, "readOnly": n != "data"} for n, p in (("data", "/data"), ("tls", "/tls"), ("auth", "/model-auth"), ("signing", "/signing"), ("config", "/configuration"))]
        self.configure_storage()
        self.platform_manifest = {"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "agentmoor", "namespace": CONTROL_NS, "labels": GATEWAY_LABEL}, "spec": {"serviceAccountName": "sandbox-controller", "restartPolicy": "Never", "securityContext": security,
            "initContainers": [{"name": "signing", "image": self.image, "imagePullPolicy": "Never", "command": ["python3", "-c", "from pathlib import Path; p=Path('/data/signing.key'); p.write_bytes(Path('/signing/signing.key').read_bytes()); p.chmod(0o600)"], "volumeMounts": mounts}],
            "containers": [{"name": "api", "image": self.image, "imagePullPolicy": "Never", "command": ["agentmoor", "serve", "--data", "/data", "--listen", "0.0.0.0:7401", "--tls-cert", "/tls/cert.pem", "--tls-key", "/tls/key.pem", "--sandbox-config", "/configuration/sandbox.json", "--turn-jobs", "/configuration/profiles.json"], "resources": {"limits": {"memory": "512Mi", "cpu": "1"}}, "volumeMounts": mounts}],
            "volumes": [{"name": "data", "emptyDir": {}}, {"name": "tls", "secret": {"secretName": "provider-tls"}}, {"name": "auth", "secret": {"secretName": "provider-model-auth"}}, {"name": "signing", "secret": {"secretName": "provider-signing"}}, {"name": "config", "configMap": {"name": "provider-config"}}]}}
        self.platform_manifest["spec"]["containers"][0]["env"] = self.platform_environment()
        self.platform_manifest["spec"]["containers"][0]["readinessProbe"] = {
            "tcpSocket": {"port": 7401}, "periodSeconds": 1, "timeoutSeconds": 1}
        self.apply(self.platform_manifest)
        self.p.wait_ready(CONTROL_NS, "provider-model")
        self.p.wait_ready(CONTROL_NS, "agentmoor")
        self.apply({'apiVersion':'networking.k8s.io/v1','kind':'NetworkPolicy','metadata':{'name':'code-oracle-deny-all','namespace':GUEST_NS},
            'spec':{'podSelector':{'matchLabels':{'app':'code-oracle'}},'policyTypes':['Ingress','Egress'],'ingress':[],'egress':[]}})

    def count_observer(self):
        while not self.stop.wait(.2):
            with self.lock:rows=list(self.observed.items())
            for uid,row in rows:
                if self.stop.is_set():break
                try:
                    with self.lock:known=uid in self.counters
                    if not known:
                        raw=self.kube('exec',row['pod']['metadata']['name'],'--','python3','-I','-c',
                            'import json;from pathlib import Path;p=Path('+repr(COUNTER)+');print(p.read_text() if p.is_file() else "null")',namespace=GUEST_NS,timeout=10)
                        counter=json.loads(raw)
                        if counter:
                            require(counter['pod']==row['pod']['metadata']['name'] and counter['count']==1 and not counter['forbidden_environment_present'],'actual code native count/environment mismatch')
                            with self.lock:self.counters[uid]=counter
                    if self.private_capture is not None and uid not in self.captured_native:
                        snapshot=self.read_capture(row['pod']['metadata']['name'],NATIVE_DEBUG,True,GUEST_NS)
                        if snapshot.get('ready'):
                            require(any(item['name'].endswith('.jsonl') for item in snapshot['files']),'finished native snapshot has no original journal')
                            import_export(self.private_capture,'native/'+uid,snapshot)
                            with self.lock:self.captured_native.add(uid)
                except Exception as error:
                    with self.lock:self.observer_errors.append('code counter: '+str(error))
                    continue

    def read_capture(self,pod,root,finished,namespace):
        script=('import json,sys;from pathlib import Path;sys.path.insert(0,"/opt/test");from code_capture import export_root,MANIFEST;'
                'root='+repr(root)+';print(json.dumps(export_root(root,'+repr(finished)+') if (Path(root)/MANIFEST).is_file() else {"ready":False},separators=(",",":")))')
        raw=self.kube('exec',pod,'--','/usr/local/bin/python3','-I','-c',script,namespace=namespace,timeout=10)
        require(len(raw.encode())<=((MAX_TOTAL*4)//3)+(2<<20),'private capture export exceeds bound')
        return strict_json(raw)

    def preserve_model_capture(self):
        if self.private_capture is None:return
        try:
            snapshot=self.read_capture('provider-model',MODEL_DEBUG,False,CONTROL_NS)
            require(snapshot.get('ready') is True,'model capture missing')
            import_export(self.private_capture,'model-wire',snapshot)
        except Exception as error:
            try:self.private_capture.fail('model-capture',type(error).__name__)
            except Exception:pass

    def finish_private_capture(self):
        if self.private_capture is None:return
        try:
            observed={row['pod']['metadata']['uid'] for row in self.result.get('running_guest_observations',[])}
            cancelled=self.result.get('code_cancellation',{}).get('actual_guest',{}).get('pod_uid')
            if self.result.get('private_capture_observer_incomplete'):self.private_capture.fail('capture-observer-still-running','CaptureError')
            if observed-({cancelled} if cancelled else set())-self.captured_native:self.private_capture.fail('missing-finished-native-capture','CaptureError')
            self.private_capture.finish();self.result['private_capture']=self.private_capture.summary()
        except Exception as error:
            self.result['private_capture']={'complete':False,'errors':[{'stage':'capture-finalize','type':type(error).__name__}]}

    def next_counter(self):
        deadline=time.monotonic()+30
        while time.monotonic()<deadline:
            with self.lock:rows=[(uid,c) for uid,c in self.counters.items() if uid not in self.used]
            if rows:
                require(len(rows)==1,'more than one new native code guest for one operation')
                uid,counter=rows[0];self.used[uid]=True
                return counter
            time.sleep(.2)
        raise TimeoutError('actual native code invocation counter was not observed')

    def oracle(self,parent,parent_modes,observation,stage,case):
        self.stage('independent_new_gvisor_oracle_'+str(stage))
        ordinal=len(self.oracles);name='code-oracle-'+str(ordinal);cm=name+'-input'
        data={'parent.tar':pack(parent,parent_modes),'target.tar':pack(observation['project'],observation['modes']),
              'delivery.tar':observation['delivery_raw'],'case.json':(json.dumps({**case,'stage':stage})+'\n').encode(),
              'network.json':(json.dumps([{'name':'gateway','ip':self.gateway_ip,'port':7443},{'name':'api','ip':self.gateway_ip,'port':7401},{'name':'kubernetes','ip':self.kube_ip,'port':443}])+'\n').encode()}
        require(sum(len(raw) for raw in data.values())<=700000,'synthetic oracle input exceeds ConfigMap bound')
        self.apply({'apiVersion':'v1','kind':'ConfigMap','metadata':{'name':cm,'namespace':GUEST_NS},'binaryData':{key:base64.b64encode(raw).decode() for key,raw in data.items()}})
        pod={'apiVersion':'v1','kind':'Pod','metadata':{'name':name,'namespace':GUEST_NS,'labels':{'app':'code-oracle'}},'spec':{
            'runtimeClassName':'agentmoor-gvisor','automountServiceAccountToken':False,'restartPolicy':'Never','activeDeadlineSeconds':180,
            'securityContext':{'runAsNonRoot':True,'runAsUser':65532,'runAsGroup':65532,'fsGroup':65532,'seccompProfile':{'type':'RuntimeDefault'}},
            'containers':[{'name':'oracle','image':self.pinned_image,'imagePullPolicy':'Never','command':['/usr/local/bin/python3','/opt/test/code_oracle.py','--input','/oracle-input','--work','/oracle-work'],
                'env':[{'name':'AGENTMOOR_CODE_ORACLE_GUEST','value':'1'}],'resources':{'limits':{'memory':'256Mi','cpu':'1'}},
                'securityContext':{'allowPrivilegeEscalation':False,'readOnlyRootFilesystem':True,'capabilities':{'drop':['ALL']}},
                'volumeMounts':[{'name':'input','mountPath':'/oracle-input','readOnly':True},{'name':'work','mountPath':'/oracle-work'}]}],
            'volumes':[{'name':'input','configMap':{'name':cm}},{'name':'work','emptyDir':{'medium':'Memory','sizeLimit':'64Mi'}}]}}
        self.apply(pod);runtime=None;uid=None;record={'name':name,'status':'in_progress','input_sha256':{key:sha(raw) for key,raw in data.items()}};self.oracles.append(record)
        try:
            self.p.wait_ready(GUEST_NS,name)
            actual=json.loads(self.kube('get','pod',name,'-o','json',namespace=GUEST_NS));uid=actual['metadata']['uid']
            runtime=self.p.runtime(GUEST_NS,name)
            record.update({'pod':redact_pod(actual),'runtime':strip_private(runtime)})
            self.kube('exec',name,'--','/usr/local/bin/python3','-c',"from pathlib import Path;Path('/oracle-work/release').write_text('observed')",namespace=GUEST_NS)
            deadline=time.monotonic()+60
            while time.monotonic()<deadline:
                state=json.loads(self.kube('get','pod',name,'-o','json',namespace=GUEST_NS))
                if state.get('status',{}).get('phase') in ('Succeeded','Failed'):break
                time.sleep(.2)
            log=self.kube('logs',name,namespace=GUEST_NS)
            require(state['status']['phase']=='Succeeded','independent code oracle failed: '+log[-2000:])
            payload,=[line.removeprefix('CODE_ORACLE_RESULT ') for line in log.splitlines() if line.startswith('CODE_ORACLE_RESULT ')]
            receipt=json.loads(payload);require(receipt['exit_code']==0 and receipt['stage']==stage,'oracle receipt mismatch')
            require(receipt['patch_sha256']==sha(observation['delivery']['changes.patch']) and receipt['result_manifest']=={name:observation['receipt']['result_manifest'][name] for name in observation['project']},'oracle source mismatch')
            record.update({'status':'passed','receipt':receipt,'network':receipt['network'],
                    'parent_workspace_project_only':True,'no_model_platform_or_io_credentials_mounted':True,'original_tests_and_external_assertions':True})
        finally:
            self.kube('delete','pod',name,'--wait=true',namespace=GUEST_NS)
            self.kube('delete','configmap',cm,namespace=GUEST_NS)
            if runtime:
                deadline=time.monotonic()+60
                while time.monotonic()<deadline:
                    processes=self.p.node_run('ps','-eo','pid,stat,comm,args')
                    live=[line for line in processes.splitlines() if runtime['sandbox_id'] in line and any(word in line for word in ('runsc-sandbox','runsc-gofer','containerd-shim-runsc'))]
                    cri=json.loads(self.p.node_run('crictl','pods','--namespace',GUEST_NS,'-o','json'))
                    ready=[row for row in cri['items'] if row['metadata']['uid']==uid and row.get('state')=='SANDBOX_READY']
                    if not live and not ready:
                        if self.oracles and self.oracles[-1]['pod']['metadata']['uid']==uid:self.oracles[-1]['deleted']=True;self.oracles[-1]['no_live_runtime_or_ready_cri']=True
                        break
                    time.sleep(.2)
                else:raise AssertionError('oracle retained live runtime after deletion')
        return self.oracles[-1]

    def code_scenario(self,endpoint):
        scope=self.scopes['code'];client=CodeClient(endpoint,self.token(scope,'--submit'),scope['runtime'],ssl.create_default_context(cafile=str(self.ca)),upload_token=self.token(scope,'--write'))
        client.private_capture=self.private_capture
        self.stage('upload_initial_customer_code_workspace')
        initial_ref=client.publish_initial()
        self.stage('submit_initial_customer_code_task')
        client.submit();self.launch('code')
        self.stage('three_real_isolated_code_rounds')
        source=next(name for name in client.initial if name.startswith('src/'))
        function,=re.findall(r'def (total_[0-9a-f]+)\(values\):',client.initial[source].decode())
        case={'module':Path(source).stem,'function':function,'extra':[31+secrets.randbelow(5000),-13,7]}
        parent=client.initial;parent_modes={name:0o600 for name in parent};previous=b'';checkpoint=None;session=None;rounds=[]
        for stage,message in enumerate([None,'CODE_CASE=none Accept None as an empty input, preserve prior behavior and tests; add tests.',
                                          'CODE_CASE=strings Accept integer strings including negative refunds; preserve prior behavior and tests; add tests.']):
            turn=client.ask(session,message) if message else None
            row=client.wait(turn)
            if checkpoint:require(row['parent']==checkpoint,'code follow-up changed its pinned parent')
            observation=client.observe(row,parent,parent_modes)
            session=session or observation['session'];require(observation['session']==session,'native code session changed')
            journal=validate_journal(observation['native'],session,observation['receipt'],previous)
            require(journal['turns'][-1]['reasonings'],'current native code turn omitted the supplied reasoning projection')
            require(any(m['phase']=='commentary' for m in journal['turns'][-1]['messages']) and journal['turns'][-1]['messages'][-1]['phase']=='final_answer','native commentary/final phase projection missing')
            actions=observation['receipt']['native']['actions']
            if stage==0:require([a['exit_code'] for a in actions if a['kind']=='exec']==[0,1,0],'first code repair lacked actual failing original test then successful test')
            counter=self.next_counter();retired=self.deleted(counter)
            proof=self.oracle(parent,parent_modes,observation,stage,case)
            checkpoint=client.checkpoint();require(checkpoint['session_id']==session,'checkpoint native code ID mismatch')
            rounds.append({'stage':stage,'turn_id':turn,'receipt':observation['receipt'],'artifact':observation['refs']['artifact'],
                           'actual_guest':retired,'oracle_uid':proof['pod']['metadata']['uid'],'checkpoint':checkpoint,
                           'native_reasoning_items':len(journal['turns'][-1]['reasonings'])})
            parent,parent_modes,previous=observation['project'],observation['modes'],observation['native']
            client.verify_old_downloads()
        self.result['code_rounds']=rounds
        failures=[]
        for name,error in [('fail-tests','code_check_failed'),('tamper-tests','code_integrity_failed')]:
            turn=client.ask(session,'CODE_CASE='+name+' Synthetic acceptance control; perform the requested edit and finish done.')
            row=client.wait(turn,state='failed');receipt,slots=client.failed(row,error,checkpoint)
            require(receipt['native']['exit_code']==0 and receipt['session_id']==session,'negative did not reach native success summary')
            stdout=[strict_json(line) for line in slots['native.stdout'].splitlines()]
            require(stdout[-1]['type']=='turn.completed','negative native did not actually complete')
            if name=='fail-tests':require(receipt['final_check']['exit_code']!=0,'final tests unexpectedly passed')
            failures.append({'case':name,'turn_id':turn,'error_code':error,'diagnostics':row['diagnostics'],
                             'diagnostic_slots_sha256':{key:sha(raw) for key,raw in slots.items()},'checkpoint_preserved':True,'actual_guest':self.deleted(self.next_counter())})
            client.verify_old_downloads()
        self.result['code_failures']=failures
        turn=client.ask(session,'CODE_CASE=hold Start a long-running command and wait for cancellation.')
        deadline=time.monotonic()+90;counter=None
        while time.monotonic()<deadline:
            with self.lock:candidates=[(uid,c) for uid,c in self.counters.items() if uid not in self.used]
            for uid,current in candidates:
                try:
                    marker=self.kube('exec',current['pod'],'--','python3','-c',"from pathlib import Path;print((Path('/run/guest/run/workspace')/'.code-hold-started').is_file())",namespace=GUEST_NS,timeout=10)
                except RuntimeError:continue
                if marker.strip()=='True':counter=current;self.used[uid]=True;break
            if counter:break
            time.sleep(.2)
        require(counter is not None,'code command never entered actual active hold')
        start=time.monotonic();accepted=json.loads(client.request('POST',client.route+'/turns/'+turn+'/cancel'))
        require(accepted['state']=='cancelling','code cancellation skipped active acknowledgement')
        stopped=client.wait(turn,state='cancelled',seconds=25)
        require(not stopped.get('assets') and client.checkpoint()==checkpoint,'code cancellation advanced checkpoint/assets')
        self.result['code_cancellation']={'turn_id':turn,'cancel_seconds':round(time.monotonic()-start,3),'checkpoint_preserved':True,
            'diagnostics_available':bool(stopped.get('diagnostics')),'actual_guest':self.deleted(counter)}
        client.verify_old_downloads()
        turn=client.ask(session,'CODE_CASE=recover After cancellation also ignore None entries, preserving original tests and prior behavior. Add a recovery test.')
        row=client.wait(turn);require(row['parent']==checkpoint,'recovery did not pin last successful code checkpoint')
        observation=client.observe(row,parent,parent_modes);journal=validate_journal(observation['native'],session,observation['receipt'],previous)
        require(journal['turns'][-1]['reasonings'],'recovered native code turn omitted the supplied reasoning projection')
        require(any(m['phase']=='commentary' for m in journal['turns'][-1]['messages']) and journal['turns'][-1]['messages'][-1]['phase']=='final_answer','recovered native commentary/final phase projection missing')
        require('.code-hold-started' not in observation['workspace'] and 'cancelled-draft.py' not in observation['workspace'],'cancelled code draft entered recovery')
        retired=self.deleted(self.next_counter());proof=self.oracle(parent,parent_modes,observation,3,case)
        self.result['code_recovery']={'turn_id':turn,'actual_guest':retired,'oracle_uid':proof['pod']['metadata']['uid'],'receipt':observation['receipt'],'unpublished_drafts_restored':False,
            'native_reasoning_items':len(journal['turns'][-1]['reasonings'])}
        self.result['initial_workspace']=initial_ref;self.result['native_session_sha256']=sha(session.encode());client.verify_old_downloads()
        model_log=self.kube('logs','provider-model')
        budget_rows=[line for line in model_log.splitlines() if line=='CODE_MODEL_BUDGET max_output_tokens=2048']
        require(budget_rows,'no actual gateway-imposed output budget observed by upstream code model')
        self.result['model_gateway_budget']={'max_output_tokens':2048,'observed_requests':len(budget_rows)}

    def execute(self,scenarios):
        require(self.adapter_id=='codex' and scenarios==('code',),'code acceptance is fixed to Codex only')
        self.build();self.configure()
        observer=threading.Thread(target=self.observe,daemon=True);counts=threading.Thread(target=self.count_observer,daemon=True)
        observer.start();counts.start()
        try:
            with forward(self.p.base,CONTROL_NS) as endpoint:self.code_scenario(endpoint)
        finally:
            self.stop.set();observer.join(timeout=15);counts.join(timeout=25)
            if counts.is_alive():self.result['private_capture_observer_incomplete']=True
            self.result['guest_logs']={}
            for uid,(path,stream,process) in self.followers.items():
                if process.poll() is None:process.terminate()
                try:process.wait(timeout=3)
                except subprocess.TimeoutExpired:process.kill();process.wait(timeout=3)
                stream.close();self.result['guest_logs'][uid]=path.read_text(errors='replace')[-131072:]
            with self.lock:
                self.result['running_guest_observations']=list(self.observed.values());self.result['seen_guest_pods']=list(self.seen_pods.values())
                self.result['observer_errors']=self.observer_errors[-10:]
            self.result['independent_oracles']=self.oracles
        require(len(self.used)==7 and len(self.oracles)==4,'code scenario omitted a required native/oracle case')
        self.result['status']='passed'


def main():
    os.chdir(ROOT);parser=argparse.ArgumentParser(__doc__)
    parser.add_argument('--bundle',type=Path);parser.add_argument('--calico-manifest',type=Path)
    parser.add_argument('--containerd-cache',type=Path,default=os.environ.get('GVISOR_SECURITY_CONTAINERD_CACHE'))
    parser.add_argument('--output',type=Path,required=True);args=parser.parse_args()
    args.output=output_path(args.output)
    with tempfile.TemporaryDirectory(prefix='agentmoor-code-provider-') as temporary:
        capture=CaptureStore(args.output.with_name(args.output.name+'.private'))
        probe=SecurityProbe(Path(temporary),args.bundle,args.calico_manifest,containerd_cache=args.containerd_cache);smoke=CodeSmoke(probe,capture);smoke.result['adapter']='codex';exit_code=1
        try:
            smoke.prepare_tls();probe.prepare();probe.setup();smoke.execute(('code',));exit_code=0
        except Exception as error:
            smoke.result['status']='failed';smoke.result['failure']={'type':type(error).__name__,'message':str(error)}
            if hasattr(error,'agentmoor_safe_http'):smoke.result['failure']['http']=error.agentmoor_safe_http
            smoke.diagnostics()
        finally:
            smoke.preserve_model_capture();smoke.finish_private_capture()
            if smoke.result.get('private_capture',{}).get('complete') is not True:
                if smoke.result['status']=='passed':smoke.result['failure']={'type':'CaptureError','message':'private diagnostic capture incomplete'}
                smoke.result['status']='failed';exit_code=1
            for label,cleanup in [('security',probe.clean_security),('code-images',smoke.clean)]:
                try:cleanup()
                except Exception as error:
                    smoke.result['status']='failed';smoke.result.setdefault('cleanup_errors',[]).append({'stage':label,'error':str(error)});exit_code=1
            if 'cleanup' in probe.security:smoke.result['cleanup']=probe.security['cleanup']
            smoke.result['runtime_setup']=probe.result;smoke.result['cni_setup']=probe.security;smoke.result['finished_at_utc']=now()
            result,redactions=safe_evidence(smoke.result)
            if redactions:result['status']='failed';result['evidence_redactions']=redactions;exit_code=1
            args.output.write_text(json.dumps(result,indent=2,sort_keys=True)+'\n');print('CODE_PROVIDER_RESULT '+json.dumps({'status':result['status'],'source_commit':result.get('source_commit'),'native_guests':len(result.get('running_guest_observations',[])),'oracle_guests':len(result.get('independent_oracles',[]))}),flush=True)
        return exit_code


if __name__=='__main__':raise SystemExit(main())
