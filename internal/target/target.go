// Package target parses and resolves a Target: the set of processes a Clock
// Shift applies to. A Target is written "pid:<pid>", "tree:<pid>",
// "cgroup:<path>" or "k8s:<namespace>/<label-selector>".
package target

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Kind says how a Target selects processes.
type Kind string

const (
	// PID selects one process.
	PID Kind = "pid"
	// Tree selects a process and every process descended from it, as of the
	// moment it is resolved.
	Tree Kind = "tree"
	// K8s selects the processes of the pods in a namespace that match a label
	// selector and run on this node. See k8s.go.
	K8s Kind = "k8s"
	// Cgroup selects every process in a cgroup v2 directory and its
	// descendants, including processes that join later (the reconciler picks
	// those up).
	Cgroup Kind = "cgroup"
)

// Watchable reports whether processes can join the Target later, so a server
// should keep checking it for new members (cgroups, and pods by label).
func (k Kind) Watchable() bool { return k == Cgroup || k == K8s }

// ErrNotFound means the Target names a process or cgroup that does not exist.
var ErrNotFound = errors.New("target not found")

// Target is a parsed Target.
type Target struct {
	Kind Kind
	PID  int    // for PID and Tree
	Path string // for Cgroup: the path as given, cleaned

	Namespace string // for K8s
	Selector  string // for K8s: a label selector such as app=api,tier!=db
}

// Parse parses "pid:<pid>", "tree:<pid>" or "cgroup:<path>".
//
// A cgroup path is either an absolute path under the cgroup2 mount
// ("/sys/fs/cgroup/user.slice") or a path relative to that mount, with or
// without a leading slash ("/user.slice", the form /proc/<pid>/cgroup prints).
func Parse(s string) (Target, error) {
	kind, val, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok || val == "" {
		return Target{}, fmt.Errorf("invalid target %q: want pid:<pid>, tree:<pid>, cgroup:<path> or k8s:<namespace>/<selector>", s)
	}
	switch Kind(kind) {
	case PID, Tree:
		pid, err := strconv.Atoi(val)
		if err != nil || pid <= 0 {
			return Target{}, fmt.Errorf("invalid target %q: %q is not a positive process id", s, val)
		}
		return Target{Kind: Kind(kind), PID: pid}, nil
	case Cgroup:
		// Check before cleaning: Clean would fold ".." away and hide it.
		for _, part := range strings.Split(val, string(filepath.Separator)) {
			if part == ".." {
				return Target{}, fmt.Errorf("invalid target %q: cgroup path may not contain ..", s)
			}
		}
		return Target{Kind: Cgroup, Path: filepath.Clean(val)}, nil
	case K8s:
		return parseK8s(s, val)
	default:
		return Target{}, fmt.Errorf("invalid target %q: unknown kind %q (want pid, tree, cgroup or k8s)", s, kind)
	}
}

// String returns the canonical spelling of t, which Parse accepts.
func (t Target) String() string {
	if t.Kind == PID || t.Kind == Tree {
		return string(t.Kind) + ":" + strconv.Itoa(t.PID)
	}
	if t.Kind == K8s {
		return "k8s:" + t.Namespace + "/" + t.Selector
	}
	return "cgroup:" + t.Path
}

// Process is one member of a resolved Target.
type Process struct {
	PID     int    `json:"pid"`
	Comm    string `json:"comm"`
	Cmdline string `json:"cmdline,omitempty"`
	// Pod is "<namespace>/<name>" for a process of a Kubernetes Target.
	Pod string `json:"pod,omitempty"`
	// Node is the node the process runs on, when Jetlag knows it.
	Node string `json:"node,omitempty"`
}

// Skipped is a process the Target matched but that Jetlag will never touch.
type Skipped struct {
	PID    int    `json:"pid"`
	Comm   string `json:"comm,omitempty"`
	Reason string `json:"reason"`
}

// Resolution is the outcome of resolving a Target.
type Resolution struct {
	Processes []Process
	Skipped   []Skipped
	// Notes explain an empty or partial result, such as a pod that is not
	// running yet.
	Notes []string
}

// Resolver turns a Target into processes by reading /proc and the cgroup
// filesystem. The zero value reads the real ones.
type Resolver struct {
	ProcRoot   string // default /proc
	CgroupRoot string // default /sys/fs/cgroup
	Self       int    // never resolved; default os.Getpid()

	// Pods lists pods for K8s Targets. Without it they cannot be resolved.
	Pods PodLister
	// Node is the node this Jetlag runs on. K8s Targets resolve only pods
	// scheduled there; empty means every pod the lister returns.
	Node string
}

func (r Resolver) proc() string {
	if r.ProcRoot != "" {
		return r.ProcRoot
	}
	return "/proc"
}

func (r Resolver) cgroup() string {
	if r.CgroupRoot != "" {
		return r.CgroupRoot
	}
	return "/sys/fs/cgroup"
}

func (r Resolver) self() int {
	if r.Self != 0 {
		return r.Self
	}
	return os.Getpid()
}

// Resolve lists the processes t selects right now. It reads, and changes
// nothing. A Target that selects nothing is not an error for a cgroup (it may
// fill up later) but is ErrNotFound for a PID.
func (r Resolver) Resolve(t Target) (Resolution, error) {
	switch t.Kind {
	case PID:
		return r.resolvePID(t.PID)
	case Tree:
		return r.resolveTree(t.PID)
	case Cgroup:
		return r.resolveCgroup(t.Path)
	case K8s:
		return r.resolveK8s(t)
	default:
		return Resolution{}, fmt.Errorf("unknown target kind %q", t.Kind)
	}
}

func (r Resolver) resolvePID(pid int) (Resolution, error) {
	if pid == r.self() {
		return Resolution{}, fmt.Errorf("refusing to shift Jetlag's own process (pid %d)", pid)
	}
	info, err := r.inspect(pid)
	if errors.Is(err, fs.ErrNotExist) {
		return Resolution{}, fmt.Errorf("%w: no process %d", ErrNotFound, pid)
	}
	if err != nil {
		return Resolution{}, err
	}
	if info.skip != "" {
		return Resolution{}, fmt.Errorf("process %d (%s) cannot be shifted: %s", pid, info.comm, info.skip)
	}
	return Resolution{Processes: []Process{info.process()}}, nil
}

// resolveTree lists pid and all its descendants, found by walking the parent
// pids in /proc. The root must exist; descendants that exit meanwhile are
// dropped.
func (r Resolver) resolveTree(root int) (Resolution, error) {
	if root == r.self() {
		return Resolution{}, fmt.Errorf("refusing to shift Jetlag's own process (pid %d)", root)
	}
	if _, err := r.inspect(root); errors.Is(err, fs.ErrNotExist) {
		return Resolution{}, fmt.Errorf("%w: no process %d", ErrNotFound, root)
	} else if err != nil {
		return Resolution{}, err
	}
	entries, err := os.ReadDir(r.proc())
	if err != nil {
		return Resolution{}, err
	}
	children := map[int][]int{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if ppid, ok := r.parentOf(pid); ok {
			children[ppid] = append(children[ppid], pid)
		}
	}
	var pids []int
	queue := []int{root}
	seen := map[int]bool{root: true}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		pids = append(pids, pid)
		for _, c := range children[pid] {
			if !seen[c] {
				seen[c] = true
				queue = append(queue, c)
			}
		}
	}
	sort.Ints(pids)
	var res Resolution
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
		res.Processes = append(res.Processes, info.process())
	}
	return res, nil
}

// parentOf reads the parent pid from /proc/<pid>/stat.
func (r Resolver) parentOf(pid int) (int, bool) {
	raw, err := os.ReadFile(filepath.Join(r.proc(), strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, false
	}
	stat := string(raw)
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return 0, false
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	return ppid, err == nil
}

func (r Resolver) resolveCgroup(path string) (Resolution, error) {
	root := filepath.Clean(r.cgroup())
	dir := path
	if dir != root && !strings.HasPrefix(dir, root+string(filepath.Separator)) {
		dir = filepath.Join(root, dir)
	}
	st, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !st.IsDir()) {
		return Resolution{}, fmt.Errorf("%w: no cgroup %s", ErrNotFound, dir)
	}
	if err != nil {
		return Resolution{}, err
	}
	seen := map[int]bool{}
	var pids []int
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			if p == dir {
				return werr
			}
			return nil // a child cgroup may vanish while we walk
		}
		if !d.IsDir() {
			return nil
		}
		data, rerr := os.ReadFile(filepath.Join(p, "cgroup.procs"))
		if rerr != nil {
			return nil
		}
		for _, f := range strings.Fields(string(data)) {
			if pid, aerr := strconv.Atoi(f); aerr == nil && !seen[pid] {
				seen[pid] = true
				pids = append(pids, pid)
			}
		}
		return nil
	})
	if err != nil {
		return Resolution{}, err
	}
	sort.Ints(pids)
	var res Resolution
	for _, pid := range pids {
		if pid == r.self() {
			res.Skipped = append(res.Skipped, Skipped{PID: pid, Comm: "jetlag", Reason: "Jetlag's own process"})
			continue
		}
		info, err := r.inspect(pid)
		if err != nil {
			continue // exited between listing and inspection
		}
		if info.skip != "" {
			res.Skipped = append(res.Skipped, Skipped{PID: pid, Comm: info.comm, Reason: info.skip})
			continue
		}
		res.Processes = append(res.Processes, info.process())
	}
	return res, nil
}

type procInfo struct {
	pid     int
	comm    string
	cmdline string
	skip    string
}

func (p procInfo) process() Process {
	return Process{PID: p.pid, Comm: p.comm, Cmdline: p.cmdline}
}

func exited(state string) bool { return state == "Z" || state == "X" }

// threadsLive reports whether any thread of the process at dir still runs.
func (r Resolver) threadsLive(dir string) bool {
	stats, _ := filepath.Glob(filepath.Join(dir, "task", "*", "stat"))
	for _, p := range stats {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		_, rest, ok := cutLast(string(raw), ")")
		if f := strings.Fields(rest); ok && len(f) > 0 && !exited(f[0]) {
			return true
		}
	}
	return false
}

func cutLast(s, sep string) (before, after string, ok bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

// pfKthread is PF_KTHREAD in /proc/<pid>/stat's flags field.
const pfKthread = 0x00200000

// inspect reads one process. It returns fs.ErrNotExist for a process that is
// gone. A process Jetlag cannot touch has a non-empty skip reason.
func (r Resolver) inspect(pid int) (procInfo, error) {
	dir := filepath.Join(r.proc(), strconv.Itoa(pid))
	statRaw, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return procInfo{}, fs.ErrNotExist
		}
		return procInfo{}, err
	}
	// "pid (comm) S ppid ...": comm may contain spaces and parentheses, so
	// split at the last ')'.
	stat := string(statRaw)
	end := strings.LastIndexByte(stat, ')')
	start := strings.IndexByte(stat, '(')
	if start < 0 || end < start {
		return procInfo{}, fmt.Errorf("malformed %s/stat", dir)
	}
	info := procInfo{pid: pid, comm: stat[start+1 : end]}
	fields := strings.Fields(stat[end+1:])
	if len(fields) >= 7 {
		// When only the main thread has exited, the process lives on in others.
		if exited(fields[0]) && !r.threadsLive(dir) {
			info.skip = "zombie"
		}
		if flags, err := strconv.ParseUint(fields[6], 10, 64); err == nil && flags&pfKthread != 0 {
			info.skip = "kernel thread"
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "cmdline")); err == nil {
		args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		line := strings.Join(args, " ")
		if len(line) > 200 {
			line = line[:200] + "..."
		}
		info.cmdline = line
	}
	return info, nil
}
