package sandboxkube

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func TestCodeProfilePinsCheckAndOutputBudgetInPodIdentity(t *testing.T) {
	p := testProfile()
	plain, err := p.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	old, _ := json.Marshal(p)
	if strings.Contains(string(old), `"code"`) {
		t.Fatal("nil code settings changed existing profiles")
	}
	p.Code = &task.CodeConfig{CheckArgv: []string{"/usr/local/bin/python3", "-I", "-m", "unittest", "discover", "-s", "tests"}, MaxOutputBytes: 65536}
	first, err := p.Fingerprint()
	if err != nil || first == plain {
		t.Fatal("code check not bound to profile", err)
	}
	p.Code.CheckArgv[6] = "other-tests"
	second, err := p.Fingerprint()
	if err != nil || first == second {
		t.Fatal("check argv mutation kept same identity", err)
	}
	p.Code.MaxOutputBytes++
	third, err := p.Fingerprint()
	if err != nil || third == second {
		t.Fatal("check output budget mutation kept same identity", err)
	}
	for _, location := range []string{"python3", "/run/guest/check", "/tmp/check", "/proc/self/exe", "/etc/hosts"} {
		p.Code.CheckArgv[0] = location
		if p.Validate() == nil {
			t.Fatal("mutable/non-image code check accepted", location)
		}
	}
}
