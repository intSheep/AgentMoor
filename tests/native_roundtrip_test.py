"""Synthetic subprocess controls for the real native-roundtrip entry point."""
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent / "kubernetes"))
import native_roundtrip
import qwen_journal
from runtime_assets_test import qwen_fixture


class NativeOutputBoundary(unittest.TestCase):
    def test_raw_call_keeps_original_bytes_and_default_call_keeps_text_contract(self):
        with tempfile.TemporaryDirectory() as directory:
            for original in (b'{"synthetic":true}\n', b'{"synthetic":true}\r\n'):
                command = [sys.executable, "-c", "import os;os.write(1," + repr(original) + ")"]
                self.assertEqual(native_roundtrip.call(*command, cwd=directory, env=os.environ, raw_output=True), original)
                self.assertEqual(native_roundtrip.call(*command, cwd=directory, env=os.environ), '{"synthetic":true}')

    def test_turn_delivers_original_stdout_to_reader_and_refuses_missing_lf(self):
        _, template, _ = qwen_fixture(text=True)
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            executable = root / "synthetic-qwen"
            # This tiny executable models only the already-validated native
            # record shape. It does not stand in for real CLI acceptance.
            program = "#!" + sys.executable + "\n" + "template=" + repr(template) + "\n" + r'''
import json,os,pathlib,re,sys,uuid
session=sys.argv[sys.argv.index('--session-id')+1]
prompt=sys.stdin.read()
model='agentmoor-qwen-test'
cwd=os.getcwd()
for row in template:
    row['sessionId']=session
    row['cwd']=cwd
    if row['type']=='user':
        row['promptId']=session+'########0'
        row['executionContext']['modelId']=model
        row['message']['parts']=[{'text':prompt+'\n\n'}]
    if row['type']=='assistant':row['model']=model
directory=pathlib.Path(os.environ['QWEN_HOME'])/'projects'/re.sub('[^a-zA-Z0-9]','-',cwd)/'chats'
directory.mkdir(parents=True)
(directory/(session+'.jsonl')).write_bytes(b''.join((json.dumps(row)+'\n').encode()for row in template))
def record(kind,**extra):
    return dict(type=kind,uuid=str(uuid.uuid4()),session_id=session,**extra)
rows=[record('system',subtype='init',qwen_code_version='0.29.0',model=model,cwd=cwd,permission_mode='default',tools=[],mcp_servers=[]),
      record('assistant',parent_tool_use_id=None,message={'role':'assistant','model':model,'content':[{'type':'text','text':'done'}]}),
      record('result',subtype='success',is_error=False,permission_denials=[],result='done')]
wire=b''.join((json.dumps(row)+'\n').encode()for row in rows)
if os.environ['SYNTHETIC_FRAMING']=='missing-lf':wire=wire[:-1]
(pathlib.Path(os.environ['HOME'])/'actual-stdout').write_bytes(wire)
sys.stdout.buffer.write(wire)
'''
            executable.write_text(program)
            executable.chmod(0o700)
            for framing in ("complete", "missing-lf"):
                with self.subTest(framing=framing):
                    state, work = root / framing, root / (framing + "-work")
                    work.mkdir()
                    env = native_roundtrip.runtime_env(state, "http://127.0.0.1:1", "qwen-code")
                    env["SYNTHETIC_FRAMING"] = framing
                    with mock.patch.object(qwen_journal, "check_stdout", wraps=qwen_journal.check_stdout) as reader:
                        if framing == "complete":
                            native_roundtrip.turn("qwen-code", str(executable), "synthetic question", env, work, "http://127.0.0.1:1")
                        else:
                            with self.assertRaises(AssertionError):
                                native_roundtrip.turn("qwen-code", str(executable), "synthetic question", env, work, "http://127.0.0.1:1")
                        reader.assert_called_once()
                        actual = (Path(env["HOME"]) / "actual-stdout").read_bytes()
                        self.assertIsInstance(reader.call_args.args[0], bytes)
                        self.assertEqual(reader.call_args.args[0], actual)


if __name__ == "__main__":
    unittest.main()
