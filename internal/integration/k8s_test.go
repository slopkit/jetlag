//go:build linux && amd64

package integration

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlab.techtailors.net/slopkit/jetlag/internal/api"
	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
)

// A real process in its own cgroup scope stands in for a container, and a fake
// Kubernetes API for the cluster: the node agent (jetlag serve) lists "pods",
// finds the process by matching the container ID against /proc/<pid>/cgroup,
// and shifts it. There is no cluster here; what this does not cover is a real
// kubelet's IDs and API server (see docs/kubernetes.md).
func TestK8sTargetAgainstARealProcessInItsOwnCgroup(t *testing.T) {
	if _, err := exec.LookPath("systemd-run"); err != nil {
		t.Skip("systemd-run not found: cannot start a process in its own cgroup scope")
	}
	// The scope's name is only known once the program runs, but the fake API
	// is asked for it later, so the pod list reads it from a variable.
	var mu sync.Mutex
	var scope string
	var asked []string
	kube := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, r.URL.Path+"?"+r.URL.RawQuery)
		if r.URL.Path != "/api/v1/namespaces/demo/pods" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"items":[{"metadata":{"name":"x-1","namespace":"demo","uid":"u-1"},"spec":{"nodeName":"n1"},
			"status":{"phase":"Running","containerStatuses":[{"containerID":"containerd://%s"}]}}]}`, scope)
	}))
	defer kube.Close()

	// jetlag run is the agent here, because the process must be its descendant
	// to be shifted without a capability; in a cluster the DaemonSet has
	// CAP_SYS_PTRACE instead.
	j := startJetlagRunCommand(t, "print", []string{"--node", "n1", "--kube-api", kube.URL},
		"systemd-run", "--user", "--scope", "-q", "--", os.Args[0])
	pid := j.pid
	// systemd-run puts itself in the scope and then execs the program.
	var exe string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if exe, _ = os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); filepath.Base(exe) == filepath.Base(os.Args[0]) {
			break
		}
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		t.Fatal(err)
	}
	cgPath := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(raw)), "0::"))
	name := filepath.Base(cgPath)
	if !strings.HasSuffix(name, ".scope") || !strings.HasPrefix(cgPath, "/") || len(name) < 12 {
		t.Skipf("the process is not in its own scope (cgroup %q)", cgPath)
	}
	if filepath.Base(exe) != filepath.Base(os.Args[0]) {
		t.Skipf("systemd-run did not exec the program (pid %d is %s)", pid, exe)
	}
	mu.Lock()
	scope = name
	mu.Unlock()

	cl := &api.Client{BaseURL: j.url}
	const tg = "k8s:demo/app.kubernetes.io/name=x,tier=web"
	rs, err := cl.Resolve(bg, control.TargetRequest{Target: tg})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs.Processes) != 1 || rs.Processes[0].PID != pid || rs.Processes[0].Pod != "demo/x-1" || rs.Processes[0].Node != "n1" {
		t.Fatalf("resolve = %+v, want pid %d of pod demo/x-1 on n1 (the scope is the only member of its cgroup)", rs, pid)
	}
	mu.Lock()
	q := strings.Join(asked, "\n")
	mu.Unlock()
	if !strings.Contains(q, "fieldSelector=spec.nodeName%3Dn1") || !strings.Contains(q, "labelSelector=app.kubernetes.io%2Fname%3Dx%2Ctier%3Dweb") {
		t.Errorf("the agent asked the API for %q", q)
	}
	if s := j.skew(t); !within(s, 0, tolerance) {
		t.Fatalf("resolve shifted the clock: %v", s)
	}

	res, err := cl.Shift(bg, control.ShiftRequest{Target: tg, Offset: "30d"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		skipIfPtraceBlocked(t, errString(res))
		t.Fatalf("shift: %+v", res)
	}
	if s := j.skew(t); !within(s, 30*day, tolerance) {
		t.Errorf("after shifting the pod, skew %v", s)
	}
	if st, err := cl.Status(bg, control.TargetRequest{Target: tg}); err != nil || !st.OK || st.Processes[0].Mode != "advancing" || st.Processes[0].Pod != "demo/x-1" {
		t.Errorf("status = %+v, %v", st, err)
	}
	if rr, err := cl.Reset(bg, control.TargetRequest{Target: tg}); err != nil || !rr.OK || rr.Processes[0].Injected {
		t.Errorf("reset = %+v, %v", rr, err)
	}
	if s := j.skew(t); !within(s, 0, tolerance) {
		t.Errorf("after reset, skew %v", s)
	}

	// An API error is reported, not mistaken for "no pods".
	if _, err := cl.Resolve(bg, control.TargetRequest{Target: "k8s:other/app=y"}); err == nil || !strings.Contains(err.Error(), "Kubernetes API") {
		t.Errorf("a namespace the API refuses: err = %v", err)
	}
}

func TestK8sTargetWithoutAKubernetesAPIIsRefusedClearly(t *testing.T) {
	cmd := exec.Command(jetlag(t), "resolve", "--target", "k8s:demo/app=x")
	cmd.Env = append(os.Environ(), "KUBERNETES_SERVICE_HOST=", "JETLAG_URL=")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "Kubernetes API") {
		t.Errorf("err = %v out = %q", err, out)
	}
}
