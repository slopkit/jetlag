package target

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestParseK8s(t *testing.T) {
	good := map[string]Target{
		"k8s:shop/app=api":                           {Kind: K8s, Namespace: "shop", Selector: "app=api"},
		"k8s:shop/app=api,tier!=db":                  {Kind: K8s, Namespace: "shop", Selector: "app=api,tier!=db"},
		"k8s:kube-system/app.kubernetes.io/name=dns": {Kind: K8s, Namespace: "kube-system", Selector: "app.kubernetes.io/name=dns"},
		"k8s:shop/app in (api, web)":                 {Kind: K8s, Namespace: "shop", Selector: "app in (api, web)"},
	}
	for in, want := range good {
		got, err := Parse(in)
		if err != nil || got != want {
			t.Errorf("Parse(%q) = %+v, %v; want %+v", in, got, err, want)
			continue
		}
		if again, err := Parse(got.String()); err != nil || again != got {
			t.Errorf("round trip of %q: %+v, %v", in, again, err)
		}
	}
	for _, in := range []string{"k8s:", "k8s:shop", "k8s:shop/", "k8s:/app=api", "k8s:Shop/app=api", "k8s:-x/app=api", "k8s:a_b/app=api"} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) should fail", in)
		}
	}
}

// fakePods returns a fixed list and records what it was asked.
type fakePods struct {
	pods          []Pod
	err           error
	ns, sel, node string
}

func (f *fakePods) ListPods(_ context.Context, ns, sel, node string) ([]Pod, error) {
	f.ns, f.sel, f.node = ns, sel, node
	return f.pods, f.err
}

const (
	idAPI   = "3f2a9c1d7e5b4a6c8d0e1f2a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e"
	idSide  = "a1b2c3d4e5f60718293a4b5c6d7e8f90112233445566778899aabbccddeeff00"
	idOther = "ffeeddccbbaa99887766554433221100f0e0d0c0b0a090807060504030201000"
	idPause = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

// A fake node: a Burstable pod "api-1" with an app and a sidecar container
// (plus its pause sandbox), a pod of another app, and a process outside any pod.
func fakeNode(t *testing.T) *fakeSystem {
	f := newFakeSystem(t)
	cg := func(pid int, path string) {
		f.write(fmt.Sprintf("%s/%d/cgroup", f.proc, pid), "0::"+path+"\n")
	}
	f.addProc(200, "pause", "S", 0, "/pause")
	cg(200, "/kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod1111_2222.slice/cri-containerd-"+idPause+".scope")
	f.addProc(201, "api", "S", 0, "/app/api", "--port=8080")
	cg(201, "/kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod1111_2222.slice/cri-containerd-"+idAPI+".scope")
	f.addChild(201, 202, "api-worker", "S", 0)
	cg(202, "/kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod1111_2222.slice/cri-containerd-"+idAPI+".scope")
	f.addProc(203, "envoy", "S", 0, "envoy")
	cg(203, "/kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod1111_2222.slice/cri-containerd-"+idSide+".scope")
	f.addProc(210, "web", "S", 0, "web")
	cg(210, "/kubepods.slice/kubepods-besteffort.slice/kubepods-besteffort-pod3333.slice/cri-containerd-"+idOther+".scope")
	f.addProc(300, "sshd", "S", 0, "sshd")
	cg(300, "/system.slice/sshd.service")
	f.addProc(999, "jetlag", "S", 0)
	cg(999, "/kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod9999.slice/cri-containerd-"+idPause[:32]+idOther[32:]+".scope")
	return f
}

func pidsOf(res Resolution) []int {
	var out []int
	for _, p := range res.Processes {
		out = append(out, p.PID)
	}
	return out
}

func TestResolveK8sFindsTheProcessesOfThePodsContainers(t *testing.T) {
	f := fakeNode(t)
	pods := &fakePods{pods: []Pod{{
		Namespace: "shop", Name: "api-1", UID: "11111111-2222", Node: "n1", Phase: "Running",
		ContainerIDs: []string{"containerd://" + idAPI, idSide}, // one with a runtime prefix, one bare
	}}}
	r := f.resolver(999)
	r.Pods, r.Node = pods, "n1"

	tg, _ := Parse("k8s:shop/app=api")
	res, err := r.Resolve(tg)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(pidsOf(res)) != "[201 202 203]" {
		t.Errorf("processes = %v, want [201 202 203]: both containers, the worker, no pause, no other pod, no host process", pidsOf(res))
	}
	for _, p := range res.Processes {
		if p.Pod != "shop/api-1" {
			t.Errorf("process %d has Pod %q", p.PID, p.Pod)
		}
	}
	if pods.ns != "shop" || pods.sel != "app=api" || pods.node != "n1" {
		t.Errorf("the lister was asked for %q %q on %q", pods.ns, pods.sel, pods.node)
	}
}

func TestResolveK8sSkipsWhatIsNotHere(t *testing.T) {
	f := fakeNode(t)
	r := f.resolver(999)
	r.Node = "n1"
	tg, _ := Parse("k8s:shop/app=api")

	// A pod on another node, a pod that is not running, and one whose
	// containers are not on this node's /proc.
	r.Pods = &fakePods{pods: []Pod{
		{Namespace: "shop", Name: "elsewhere", Node: "n2", Phase: "Running", ContainerIDs: []string{idAPI}},
		{Namespace: "shop", Name: "starting", Node: "n1", Phase: "Pending"},
		{Namespace: "shop", Name: "ghost", Node: "n1", Phase: "Running", ContainerIDs: []string{"containerd://deadbeefdeadbeefdeadbeef"}},
		{Namespace: "shop", Name: "short", Node: "n1", Phase: "Running", ContainerIDs: []string{"abc"}},
	}}
	res, err := r.Resolve(tg)
	if err != nil || len(res.Processes) != 0 {
		t.Fatalf("got %+v, %v; want no processes and no error", res, err)
	}
	if len(res.Notes) != 3 {
		t.Errorf("notes = %q, want one each for the pending, ghost and short pods", res.Notes)
	}

	r.Pods = &fakePods{}
	if res, err = r.Resolve(tg); err != nil || len(res.Processes) != 0 || len(res.Notes) != 1 {
		t.Errorf("no pods: %+v, %v", res, err)
	}
}

func TestResolveK8sNeverReturnsJetlagItself(t *testing.T) {
	f := fakeNode(t)
	r := f.resolver(999)
	r.Pods = &fakePods{pods: []Pod{{Namespace: "x", Name: "agent", Phase: "Running", ContainerIDs: []string{idPause[:32] + idOther[32:]}}}}
	res, err := r.Resolve(Target{Kind: K8s, Namespace: "x", Selector: "a=b"})
	if err != nil || len(res.Processes) != 0 || len(res.Skipped) != 1 || res.Skipped[0].PID != 999 {
		t.Errorf("got %+v, %v; want Jetlag's own process skipped", res, err)
	}
}

func TestResolveK8sErrors(t *testing.T) {
	f := fakeNode(t)
	r := f.resolver(999)
	tg := Target{Kind: K8s, Namespace: "shop", Selector: "app=api"}
	if _, err := r.Resolve(tg); !errors.Is(err, ErrNoKubernetes) {
		t.Errorf("without a lister: %v, want ErrNoKubernetes", err)
	}
	r.Pods = &fakePods{err: errors.New("forbidden")}
	if _, err := r.Resolve(tg); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("a failing lister: %v", err)
	}
}
