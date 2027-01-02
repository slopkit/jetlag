package target

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestParse(t *testing.T) {
	tests := []struct {
		in      string
		want    Target
		wantStr string
		wantErr bool
	}{
		{"pid:1234", Target{Kind: PID, PID: 1234}, "pid:1234", false},
		{" pid:7 ", Target{Kind: PID, PID: 7}, "pid:7", false},
		{"cgroup:/sys/fs/cgroup/app.slice", Target{Kind: Cgroup, Path: "/sys/fs/cgroup/app.slice"}, "cgroup:/sys/fs/cgroup/app.slice", false},
		{"cgroup:/app.slice//web/", Target{Kind: Cgroup, Path: "/app.slice/web"}, "cgroup:/app.slice/web", false},
		{"cgroup:web", Target{Kind: Cgroup, Path: "web"}, "cgroup:web", false},
		{"tree:55", Target{Kind: Tree, PID: 55}, "tree:55", false},
		{"tree:0", Target{}, "", true},
		{"pid:0", Target{}, "", true},
		{"pid:-3", Target{}, "", true},
		{"pid:abc", Target{}, "", true},
		{"pid:", Target{}, "", true},
		{"1234", Target{}, "", true},
		{"pod:web", Target{}, "", true},
		{"cgroup:/a/../../etc", Target{}, "", true},
		{"", Target{}, "", true},
	}
	for _, tt := range tests {
		got, err := Parse(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("Parse(%q) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if err != nil {
			continue
		}
		if got != tt.want {
			t.Errorf("Parse(%q) = %+v, want %+v", tt.in, got, tt.want)
		}
		if got.String() != tt.wantStr {
			t.Errorf("Parse(%q).String() = %q, want %q", tt.in, got.String(), tt.wantStr)
		}
		again, err := Parse(got.String())
		if err != nil || again != got {
			t.Errorf("String round trip of %q = %+v, %v", tt.in, again, err)
		}
	}
}

// fakeSystem is a temporary /proc and cgroup tree.
type fakeSystem struct {
	t      *testing.T
	proc   string
	cgroup string
}

func newFakeSystem(t *testing.T) *fakeSystem {
	t.Helper()
	root := t.TempDir()
	f := &fakeSystem{t: t, proc: filepath.Join(root, "proc"), cgroup: filepath.Join(root, "cgroup")}
	for _, d := range []string{f.proc, f.cgroup} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *fakeSystem) write(path, content string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// addProc creates /proc/<pid> with the given comm, state and flags.
func (f *fakeSystem) addProc(pid int, comm, state string, flags uint64, cmdline ...string) {
	f.t.Helper()
	f.addChild(1, pid, comm, state, flags, cmdline...)
}

// addChild is addProc for a process with a given parent.
func (f *fakeSystem) addChild(ppid, pid int, comm, state string, flags uint64, cmdline ...string) {
	f.t.Helper()
	dir := filepath.Join(f.proc, fmt.Sprint(pid))
	f.write(filepath.Join(dir, "stat"), fmt.Sprintf("%d (%s) %s %d %d %d 0 -1 %d 0 0 0 0 0 0\n", pid, comm, state, ppid, pid, pid, flags))
	var raw string
	for _, a := range cmdline {
		raw += a + "\x00"
	}
	f.write(filepath.Join(dir, "cmdline"), raw)
}

func (f *fakeSystem) addCgroup(rel string, pids ...int) {
	f.t.Helper()
	var s string
	for _, p := range pids {
		s += fmt.Sprintln(p)
	}
	f.write(filepath.Join(f.cgroup, rel, "cgroup.procs"), s)
}

func (f *fakeSystem) resolver(self int) Resolver {
	return Resolver{ProcRoot: f.proc, CgroupRoot: f.cgroup, Self: self}
}

func TestResolvePID(t *testing.T) {
	f := newFakeSystem(t)
	f.addProc(100, "demo app", "S", 0, "/bin/demo", "--flag", "x y")
	f.addProc(101, "zomb", "Z", 0)
	f.addProc(102, "kworker/0:1", "I", pfKthread)
	f.addProc(999, "jetlag", "S", 0)
	r := f.resolver(999)

	res, err := r.Resolve(Target{Kind: PID, PID: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Processes) != 1 || res.Processes[0].PID != 100 || res.Processes[0].Comm != "demo app" || res.Processes[0].Cmdline != "/bin/demo --flag x y" {
		t.Errorf("unexpected resolution: %+v", res)
	}

	if _, err := r.Resolve(Target{Kind: PID, PID: 4242}); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing pid: err = %v, want ErrNotFound", err)
	}
	for _, pid := range []int{101, 102, 999} {
		if _, err := r.Resolve(Target{Kind: PID, PID: pid}); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("pid %d: err = %v, want a refusal", pid, err)
		}
	}
}

func TestResolveCgroup(t *testing.T) {
	f := newFakeSystem(t)
	f.addProc(10, "web", "S", 0, "web")
	f.addProc(11, "worker", "S", 0, "worker")
	f.addProc(12, "child", "R", 0, "child")
	f.addProc(13, "dead", "Z", 0)
	f.addProc(999, "jetlag", "S", 0)
	f.addCgroup("app.slice", 11, 10)
	f.addCgroup("app.slice/web.service", 12, 13, 999, 777) // 777 has no /proc entry: it exited
	f.addCgroup("other.slice", 99)
	r := f.resolver(999)

	for _, path := range []string{"/app.slice", "app.slice", filepath.Join(f.cgroup, "app.slice")} {
		res, err := r.Resolve(Target{Kind: Cgroup, Path: path})
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var got []int
		for _, p := range res.Processes {
			got = append(got, p.PID)
		}
		if fmt.Sprint(got) != "[10 11 12]" {
			t.Errorf("%s: processes = %v, want [10 11 12] (sorted, with descendants, without skipped)", path, got)
		}
		if len(res.Skipped) != 2 {
			t.Errorf("%s: skipped = %+v, want the zombie and Jetlag itself", path, res.Skipped)
		}
	}

	res, err := r.Resolve(Target{Kind: Cgroup, Path: "/app.slice/web.service"})
	if err != nil || len(res.Processes) != 1 || res.Processes[0].PID != 12 {
		t.Errorf("sub-cgroup: %+v, %v", res, err)
	}

	f.addCgroup("empty.slice")
	res, err = r.Resolve(Target{Kind: Cgroup, Path: "/empty.slice"})
	if err != nil || len(res.Processes) != 0 {
		t.Errorf("empty cgroup should resolve to nothing without error: %+v, %v", res, err)
	}

	if _, err := r.Resolve(Target{Kind: Cgroup, Path: "/nope.slice"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing cgroup: err = %v, want ErrNotFound", err)
	}
}

// A process lives on in its other threads when its main thread has exited.
func TestResolveAProcessWithoutItsMainThread(t *testing.T) {
	f := newFakeSystem(t)
	f.addProc(100, "app", "Z", 0)
	f.write(filepath.Join(f.proc, "100", "task", "100", "stat"), "100 (app) Z 1 100 100 0 -1 0 0\n")
	f.write(filepath.Join(f.proc, "100", "task", "101", "stat"), "101 (wor) ker) S 1 100 100 0 -1 0 0\n")
	res, err := f.resolver(999).Resolve(Target{Kind: PID, PID: 100})
	if err != nil || len(res.Processes) != 1 {
		t.Errorf("resolution = %+v, %v; want the process", res, err)
	}
	f.write(filepath.Join(f.proc, "100", "task", "101", "stat"), "101 (wor) ker) X 1 100 100 0 -1 0 0\n")
	if _, err := f.resolver(999).Resolve(Target{Kind: PID, PID: 100}); err == nil {
		t.Error("a process without a living thread was not refused")
	}
}

func TestResolveTree(t *testing.T) {
	f := newFakeSystem(t)
	f.addProc(10, "cargo", "S", 0, "cargo", "run")
	f.addChild(10, 11, "rustc", "S", 0)
	f.addChild(11, 12, "api", "R", 0, "target/debug/api")
	f.addChild(11, 13, "gone", "Z", 0)
	f.addChild(12, 14, "(sd-pam)", "S", 0)
	f.addProc(20, "other", "S", 0)
	f.addChild(20, 21, "other-child", "S", 0)
	f.addChild(10, 999, "jetlag", "S", 0)
	r := f.resolver(999)

	res, err := r.Resolve(Target{Kind: Tree, PID: 10})
	if err != nil {
		t.Fatal(err)
	}
	var got []int
	for _, p := range res.Processes {
		got = append(got, p.PID)
	}
	if fmt.Sprint(got) != "[10 11 12 14]" {
		t.Errorf("tree processes = %v, want [10 11 12 14] (the root, descendants at any depth, no other tree)", got)
	}
	if len(res.Skipped) != 2 {
		t.Errorf("skipped = %+v, want the zombie and Jetlag itself", res.Skipped)
	}
	if res, err := r.Resolve(Target{Kind: Tree, PID: 12}); err != nil || len(res.Processes) != 2 {
		t.Errorf("subtree of 12: %+v, %v", res, err)
	}
	if _, err := r.Resolve(Target{Kind: Tree, PID: 4242}); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing root: err = %v, want ErrNotFound", err)
	}
	if _, err := r.Resolve(Target{Kind: Tree, PID: 999}); err == nil {
		t.Error("a tree rooted at Jetlag itself must be refused")
	}
}
