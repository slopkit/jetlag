package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The manifests in deploy/kubernetes cannot be applied here (no cluster), so
// these tests check what a mistake would break: that the flags they pass exist,
// that the pieces agree on names, labels and ports, and that the agent gets
// exactly the privilege it needs and no more.

type manifest = map[string]any

func loadManifests(t *testing.T, name string) []manifest {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "kubernetes", name))
	if err != nil {
		t.Fatal(err)
	}
	var out []manifest
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	for {
		var m manifest
		if err := dec.Decode(&m); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if m != nil {
			out = append(out, m)
		}
	}
	return out
}

// at walks a path of map keys and slice indexes ("spec.template.spec.hostPID",
// "containers.0.args").
func at(v any, path string) any {
	for _, k := range strings.Split(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			v = x[k]
		case []any:
			i := 0
			for _, c := range k {
				i = i*10 + int(c-'0')
			}
			if i >= len(x) {
				return nil
			}
			v = x[i]
		default:
			return nil
		}
	}
	return v
}

func strs(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func container(t *testing.T, m manifest) manifest {
	t.Helper()
	c, ok := at(m, "spec.template.spec.containers.0").(map[string]any)
	if !ok {
		t.Fatalf("no container in %v", m["metadata"])
	}
	return c
}

func envNamed(c manifest, name string) manifest {
	for _, e := range c["env"].([]any) {
		if e.(map[string]any)["name"] == name {
			return e.(map[string]any)
		}
	}
	return nil
}

// flagsParse checks that the container's args are accepted by `jetlag serve`.
func flagsParse(t *testing.T, c manifest) {
	t.Helper()
	args := strs(c["args"])
	for i, a := range args {
		args[i] = strings.NewReplacer("$(NODE_NAME)", "n1", "$(POD_NAMESPACE)", "jetlag-system").Replace(a)
	}
	if args[0] != "serve" {
		t.Fatalf("args start with %q, want serve", args[0])
	}
	var sf serverFlags
	var kf kubeFlags
	fs := newFlags("serve", Env{Stderr: io.Discard, Getenv: func(string) string { return "" }})
	sf.bind(fs, Env{Getenv: func(string) string { return "" }}, "127.0.0.1:7420")
	kf.bind(fs, Env{Getenv: func(string) string { return "" }})
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args[1:]); err != nil {
		t.Fatalf("`jetlag %s` is not valid: %v", strings.Join(args, " "), err)
	}
}

func TestDaemonSetManifest(t *testing.T) {
	ds := loadManifests(t, "agent/daemonset.yaml")[0]
	if ds["kind"] != "DaemonSet" || at(ds, "spec.template.spec.hostPID") != true {
		t.Fatal("the agent must be a DaemonSet with hostPID: it resolves container processes through /proc")
	}
	if at(ds, "spec.template.spec.hostNetwork") == true {
		t.Error("the agent must not use hostNetwork: NetworkPolicy would not apply and the gateway finds it by pod IP")
	}
	c := container(t, ds)
	flagsParse(t, c)
	sc := c["securityContext"].(map[string]any)
	if sc["privileged"] != false || sc["allowPrivilegeEscalation"] != false {
		t.Errorf("securityContext = %v: the agent needs two capabilities, not a privileged container", sc)
	}
	caps := sc["capabilities"].(map[string]any)
	// DAC_OVERRIDE: without it, /proc/<pid>/mem of a product that does not run as root cannot be opened.
	if got := strs(caps["add"]); strings.Join(got, " ") != "SYS_PTRACE DAC_OVERRIDE" || strs(caps["drop"])[0] != "ALL" {
		t.Errorf("capabilities = %v, want drop ALL and add SYS_PTRACE and DAC_OVERRIDE only", caps)
	}
	if got := at(envNamed(c, "NODE_NAME"), "valueFrom.fieldRef.fieldPath"); got != "spec.nodeName" {
		t.Errorf("NODE_NAME comes from %v, want spec.nodeName", got)
	}
	if !contains(strs(c["args"]), "--node=$(NODE_NAME)") {
		t.Error("the agent must be told its node: it resolves only the pods scheduled there")
	}
	if got := at(envNamed(c, "JETLAG_TOKEN"), "valueFrom.secretKeyRef.name"); got != "jetlag-token" {
		t.Errorf("token secret = %v", got)
	}
	if contains(strs(c["args"]), "--allow-unauthenticated") {
		t.Error("the agent must not run without a token")
	}
}

func TestGatewayManifestMatchesTheAgent(t *testing.T) {
	ds := loadManifests(t, "agent/daemonset.yaml")[0]
	gw := loadManifests(t, "gateway/gateway.yaml")
	dep := gw[0]
	c := container(t, dep)
	flagsParse(t, c)
	args := strs(c["args"])
	if !contains(args, "--gateway") {
		t.Error("the gateway Deployment must pass --gateway")
	}
	// The selector the gateway uses must select the DaemonSet's pods, and the
	// port must be the one the agents listen on.
	labels := at(ds, "spec.template.metadata.labels").(map[string]any)
	sel := ""
	port := ""
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "--agents-selector="); ok {
			sel = v
		}
		if v, ok := strings.CutPrefix(a, "--agents-port="); ok {
			port = v
		}
	}
	k, v, _ := strings.Cut(sel, "=")
	if labels[k] != v {
		t.Errorf("--agents-selector=%q does not select the agents, whose labels are %v", sel, labels)
	}
	agentArgs := strs(container(t, ds)["args"])
	if !contains(agentArgs, "--listen=0.0.0.0:7420") || port != "7420" {
		t.Errorf("agents listen on %v and the gateway dials %s", agentArgs, port)
	}
	if got := at(envNamed(c, "JETLAG_TOKEN"), "valueFrom.secretKeyRef.name"); got != "jetlag-token" {
		t.Errorf("the gateway needs the same token Secret as the agents: %v", got)
	}
	svc := gw[1]
	if svc["kind"] != "Service" || at(svc, "spec.selector").(map[string]any)["app.kubernetes.io/name"] != "jetlag-gateway" {
		t.Errorf("service = %v", svc)
	}
}

func TestRBACManifestOnlyReadsPods(t *testing.T) {
	all := loadManifests(t, "rbac/rbac.yaml")
	accounts := map[string]bool{}
	for _, m := range all {
		if m["kind"] == "ServiceAccount" {
			accounts[at(m, "metadata.name").(string)] = true
		}
		if m["kind"] == "ClusterRole" || m["kind"] == "Role" {
			for _, r := range m["rules"].([]any) {
				rule := r.(map[string]any)
				for _, verb := range strs(rule["verbs"]) {
					if verb != "get" && verb != "list" && verb != "watch" {
						t.Errorf("%s may %s %v: Jetlag only reads pods", at(m, "metadata.name"), verb, rule["resources"])
					}
				}
				if got := strs(rule["resources"]); len(got) != 1 || got[0] != "pods" {
					t.Errorf("%s reads %v, want pods only", at(m, "metadata.name"), got)
				}
			}
		}
	}
	for _, f := range []string{"agent/daemonset.yaml", "gateway/gateway.yaml"} {
		m := loadManifests(t, f)[0]
		if sa := at(m, "spec.template.spec.serviceAccountName"); !accounts[sa.(string)] {
			t.Errorf("%s uses service account %v, which rbac.yaml does not create", f, sa)
		}
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
