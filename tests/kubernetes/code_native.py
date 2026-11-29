#!/usr/bin/env python3
"""Image-fixed Codex task counter; metadata lives outside the customer project."""
import json
import os
from pathlib import Path
import resource
import socket
import sys
import time
import uuid

if sys.argv[1:2]==['exec']:
    path=Path('/run/guest/run/controller/.agentmoor-code-native-count.json')
    assert path.parent.is_dir(), 'trusted guest controller directory missing'
    pod=socket.gethostname();previous=json.loads(path.read_bytes()) if path.exists() else {}
    record={'pod':pod,'nonce':str(uuid.uuid4()),'count':1,'rlimit_nproc':list(resource.getrlimit(resource.RLIMIT_NPROC)),
            'forbidden_environment_present':[name for name in ('AGENTMOOR_TOKEN_FILE','AGENTMOOR_POSTGRES_DSN','AWS_ACCESS_KEY_ID','AWS_SECRET_ACCESS_KEY') if name in os.environ]}
    if previous.get('pod')==pod:record['count']+=previous['count']
    path.write_text(json.dumps(record)+'\n');path.chmod(0o600);time.sleep(3)
os.execv('/usr/local/bin/codex',['codex',*sys.argv[1:]])
