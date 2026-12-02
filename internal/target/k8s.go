package target

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PodLister lists the pods of a namespace that match a label selector.
type PodLister interface {
	// ListPods returns the matching pods. A non-empty node limits the result
	// to pods scheduled on that node.
	ListPods(ctx context.Context, namespace, selector, node string) ([]Pod, error)
}

// Pod is what a K8s Target needs to know about a pod.
type Pod struct {
	Namespace string
	Name      string
	UID       string
	Node      string
	// Phase is the pod phase: Pending, Running, Succeeded, Failed.
	Phase string
	// ContainerIDs are the IDs of the pod's containers as the runtime reports
	// them, with or without a "containerd://" style prefix. The sandbox
	// ("pause") container is not among them, so its process is never shifted.
	ContainerIDs []string
}

func (p Pod) ref() string { return p.Namespace + "/" + p.Name }

// parseK8s parses the part of "k8s:<namespace>/<selector>" after the colon.
// The selector may itself contain slashes (app.kubernetes.io/name=api), so the
// namespace ends at the first one.
func parseK8s(whole, val string) (Target, error) {
	ns, sel, ok := strings.Cut(val, "/")
	sel = strings.TrimSpace(sel)
	if !ok || ns == "" || sel == "" {
		return Target{}, fmt.Errorf("invalid target %q: want k8s:<namespace>/<label-selector>, such as k8s:shop/app=api", whole)
	}
	if !validNamespace(ns) {
		return Target{}, fmt.Errorf("invalid target %q: %q is not a Kubernetes namespace name", whole, ns)
	}
	return Target{Kind: K8s, Namespace: ns, Selector: sel}, nil
}

func validNamespace(ns string) bool {
	if len(ns) > 63 {
		return false
	}
	for i, r := range ns {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case r == '-' && i > 0 && i < len(ns)-1:
		default:
			return false
		}
	}
	return true
}

// ErrNoKubernetes is returned for a K8s Target when Jetlag has no pod lister.
var ErrNoKubernetes = errors.New("Kubernetes Targets need access to the Kubernetes API: run jetlag serve as the node agent in the cluster, or pass --kube-api (see docs/kubernetes.md)")

// resolveK8s lists the pods and finds the processes of their containers on
// this node by matching container IDs against /proc/<pid>/cgroup. That works
// with any runtime and cgroup driver, as long as /proc shows the node's
// processes (hostPID: true in a DaemonSet).
func (r Resolver) resolveK8s(t Target) (Resolution, error) {
	if r.Pods == nil {
		return Resolution{}, ErrNoKubernetes
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pods, err := r.Pods.ListPods(ctx, t.Namespace, t.Selector, r.Node)
	if err != nil {
		return Resolution{}, fmt.Errorf("listing pods for %s: %w", t, err)
	}
	var res Resolution
	if len(pods) == 0 {
		res.Notes = append(res.Notes, "no pod matches "+t.String())
		return res, nil
	}
	cgroups := r.cgroupsByPID()
	for _, p := range pods {
		if r.Node != "" && p.Node != "" && p.Node != r.Node {
			continue
		}
		if p.Phase != "" && p.Phase != "Running" {
			res.Notes = append(res.Notes, fmt.Sprintf("pod %s is %s, not Running", p.ref(), p.Phase))
			continue
		}
		pids := matchContainers(cgroups, p.ContainerIDs)
		if len(pids) == 0 {
			res.Notes = append(res.Notes, fmt.Sprintf("no process of pod %s found on this node", p.ref()))
			continue
		}
		for _, pid := range pids {
			if pid == r.self() {
				res.Skipped = append(res.Skipped, Skipped{PID: pid, Comm: "jetlag", Reason: "Jetlag's own process"})
				continue
			}
			info, err := r.inspect(pid)
			if err != nil {
				continue
			}
			if info.skip != "" {
				res.Skipped = append(res.Skipped, Skipped{PID: pid, Comm: info.comm, Reason: info.skip})
				continue
			}
			proc := info.process()
			proc.Pod, proc.Node = p.ref(), r.Node
			res.Processes = append(res.Processes, proc)
		}
	}
	sort.Slice(res.Processes, func(i, j int) bool { return res.Processes[i].PID < res.Processes[j].PID })
	return res, nil
}

// cgroupsByPID reads /proc/<pid>/cgroup of every process.
func (r Resolver) cgroupsByPID() map[int]string {
	out := map[int]string{}
	entries, err := os.ReadDir(r.proc())
	if err != nil {
		return out
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(r.proc(), e.Name(), "cgroup"))
		if err != nil {
			continue // exited meanwhile
		}
		out[pid] = string(raw)
	}
	return out
}

// matchContainers returns the pids whose cgroup path names one of the
// containers. The ID appears in full in the path whatever the runtime and
// cgroup driver ("cri-containerd-<id>.scope", ".../<id>", "crio-<id>.scope",
// "docker-<id>.scope"). IDs shorter than 12 characters are ignored: they could
// match anything.
func matchContainers(cgroups map[int]string, ids []string) []int {
	var needles []string
	for _, id := range ids {
		if i := strings.Index(id, "://"); i >= 0 {
			id = id[i+3:]
		}
		if len(id) >= 12 {
			needles = append(needles, id)
		}
	}
	var pids []int
	for pid, cg := range cgroups {
		for _, n := range needles {
			if strings.Contains(cg, n) {
				pids = append(pids, pid)
				break
			}
		}
	}
	sort.Ints(pids)
	return pids
}
