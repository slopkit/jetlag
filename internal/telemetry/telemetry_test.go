package telemetry

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// testCLI uses temporary directories and the environment in env only.
func testCLI(t *testing.T, env map[string]string) (*CLI, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	c := New("tool", "1.2.3", "sk_test", func(k string) string { return env[k] })
	c.ConfigDir, c.DataDir = filepath.Join(dir, "config"), filepath.Join(dir, "data")
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	return c, &out, &errb
}

func TestCommandPathKeepsOnlyKnownWords(t *testing.T) {
	known := []string{"build", "config", "config set", "run"}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"config", "set", "k", "v"}, "config set"},
		{[]string{"--json", "build", "./x"}, "build"},
		{[]string{"/secret/path"}, ""},
		{nil, ""},
	} {
		if got := CommandPath(tc.args, known); got != tc.want {
			t.Errorf("CommandPath(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestSkipsHelpVersionAndAnalytics(t *testing.T) {
	for _, args := range [][]string{{}, {"--version"}, {"build", "--help"}, {"analytics", "off"}, {"-q", "help"}} {
		if !ShouldSkip(args) {
			t.Errorf("ShouldSkip(%q) = false", args)
		}
	}
	for _, args := range [][]string{{"build"}, {"release", "--version", "1.2.3"}, {"run", "--", "node", "--help"}, {"--json"}} {
		if ShouldSkip(args) {
			t.Errorf("ShouldSkip(%q) = true", args)
		}
	}
	if ShouldSkip([]string{"build"}) {
		t.Error("ShouldSkip(build) = true")
	}
}

func TestConfigRoundTripsAndDefaultsToEnabled(t *testing.T) {
	c, _, _ := testCLI(t, nil)
	if !c.ConfigEnabled() {
		t.Fatal("a missing config must count as enabled")
	}
	for _, want := range []bool{false, true} {
		if err := c.SetEnabled(want); err != nil {
			t.Fatal(err)
		}
		if got := c.ConfigEnabled(); got != want {
			t.Errorf("after SetEnabled(%t): %t", want, got)
		}
	}
	if !strings.HasSuffix(filepath.ToSlash(c.ConfigPath()), "tool/analytics.toml") {
		t.Errorf("config path %s", c.ConfigPath())
	}
}

func TestPlatformDirsFollowXDG(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix layout")
	}
	c := New("tool", "1", "k", func(k string) string {
		return map[string]string{"XDG_CONFIG_HOME": "/c", "XDG_DATA_HOME": "/d", "HOME": "/h"}[k]
	})
	if c.ConfigPath() != "/c/tool/analytics.toml" || c.InstallIDPath() != "/d/tool/analytics-install-id" {
		t.Errorf("%s %s", c.ConfigPath(), c.InstallIDPath())
	}
	c = New("tool", "1", "k", func(k string) string { return map[string]string{"HOME": "/h"}[k] })
	if c.ConfigPath() != "/h/.config/tool/analytics.toml" || c.InstallIDPath() != "/h/.local/share/tool/analytics-install-id" {
		t.Errorf("%s %s", c.ConfigPath(), c.InstallIDPath())
	}
}

func TestParseEnabledIgnoresCommentsAndOtherKeys(t *testing.T) {
	for text, want := range map[string][2]bool{
		"# x\nenabled = false # off\n": {false, true},
		"other = 1\n":                  {false, false},
		"enabled = maybe\n":            {false, false},
		"enabled=true":                 {true, true},
	} {
		enabled, ok := parseEnabled(text)
		if [2]bool{enabled, ok} != want {
			t.Errorf("parseEnabled(%q) = %t, %t", text, enabled, ok)
		}
	}
}

func TestEnvOptsOut(t *testing.T) {
	for env, want := range map[[2]string]bool{
		{"", ""}:      false,
		{"1", ""}:     true,
		{"true", ""}:  true,
		{"0", ""}:     false,
		{"false", ""}: false,
		{"", "off"}:   true,
		{"", "no"}:    true,
		{"", "on"}:    false,
	} {
		c, _, _ := testCLI(t, map[string]string{"DO_NOT_TRACK": env[0], "SLOPKIT_ANALYTICS": env[1]})
		if got := c.EnvOptsOut(); got != want {
			t.Errorf("DO_NOT_TRACK=%q SLOPKIT_ANALYTICS=%q: %t", env[0], env[1], got)
		}
	}
}

func TestCommandPrintsAndChangesTheSetting(t *testing.T) {
	c, out, errb := testCLI(t, nil)
	if code := c.Command("off"); code != 0 || out.String() != "analytics: off\n" {
		t.Fatalf("off: %d %q %q", code, out, errb)
	}
	out.Reset()
	if code := c.Command(""); code != 0 || out.String() != "analytics: off\n" {
		t.Fatalf("show: %d %q", code, out)
	}
	out.Reset()
	if code := c.Command("on"); code != 0 || out.String() != "analytics: on\n" {
		t.Fatalf("on: %d %q", code, out)
	}
	if code := c.Command("maybe"); code != 2 || errb.String() != "usage: tool analytics [on|off]\n" {
		t.Fatalf("maybe: %d %q", code, errb)
	}

	c, out, _ = testCLI(t, map[string]string{"DO_NOT_TRACK": "1"})
	c.Command("")
	if out.String() != "analytics: off\n(turned off by DO_NOT_TRACK or SLOPKIT_ANALYTICS)\n" {
		t.Errorf("DO_NOT_TRACK: %q", out)
	}
}

func TestInstallIDIsCreatedOnceWithMode0600AndANotice(t *testing.T) {
	c, _, errb := testCLI(t, nil)
	first := c.InstallID()
	if !isUUID(first) {
		t.Fatalf("not a UUID: %q", first)
	}
	if !strings.Contains(errb.String(), "tool: anonymous telemetry is enabled by default.") ||
		!strings.Contains(errb.String(), "Disable with `tool analytics off` or DO_NOT_TRACK=1.") {
		t.Errorf("notice: %q", errb)
	}
	errb.Reset()
	if c.InstallID() != first || errb.Len() != 0 {
		t.Errorf("second call: changed id or printed %q", errb)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(c.InstallIDPath())
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("mode: %v %v", info.Mode(), err)
		}
	}
}

func TestBuildNamesProductMetricsAndDropsArguments(t *testing.T) {
	c, _, _ := testCLI(t, nil)
	event, points := c.Build("11111111-1111-4111-8111-111111111111", "build", 3, 0)
	props := event["properties"].(map[string]any)
	if event["event"] != CommandEvent || event["type"] != "track" ||
		props["product"] != "tool" || props["command"] != "build" || props["exitCode"] != 3 ||
		props["durationMs"] != int64(1) || props["cliVersion"] != "1.2.3" || props["tool.cli.command_count"] != 1 {
		t.Errorf("event: %v", event)
	}
	if len(points) != 2 || points[0]["name"] != "tool.cli.command_count" || points[1]["name"] != "tool.cli.duration_ms" {
		t.Fatalf("points: %v", points)
	}
	if _, ok := points[0]["attributes"].(map[string]any)["durationMs"]; ok {
		t.Error("metric attributes must not carry durationMs")
	}
}

func TestUnsafeVersionsBecomeUnknown(t *testing.T) {
	for in, want := range map[string]string{"0.6.1-rc.1+abc": "0.6.1-rc.1+abc", "dev build": "unknown", "/nix/store/x": "unknown", "dev": "unknown"} {
		if got := safeVersion(in); got != want {
			t.Errorf("safeVersion(%q) = %q", in, got)
		}
	}
}

func TestOSAndArchAreNodeStyle(t *testing.T) {
	if name := hostOS(); name == "windows" {
		t.Errorf("os %q", name)
	}
	if arch := hostArch(); arch == "amd64" || arch == "386" {
		t.Errorf("arch %q", arch)
	}
}

type request struct {
	path, auth, contentType string
	body                    map[string]any
}

func collector(t *testing.T) (*httptest.Server, func() []request) {
	t.Helper()
	var mu sync.Mutex
	var got []request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(b, &body); err != nil {
			t.Errorf("%s: body %q: %v", r.URL.Path, b, err)
		}
		mu.Lock()
		got = append(got, request{r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), body})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []request { mu.Lock(); defer mu.Unlock(); return append([]request(nil), got...) }
}

func TestRunSendsTheEventAndMetrics(t *testing.T) {
	srv, got := collector(t)
	c, _, _ := testCLI(t, map[string]string{"SLOPKIT_ANALYTICS_HOST": srv.URL + "/", "CI": "true"})
	if code := c.Run([]string{"build", "/secret/path"}, "build", func() int { return 7 }); code != 7 {
		t.Fatalf("code %d", code)
	}
	reqs := got()
	if len(reqs) != 2 || reqs[0].path != "/v1/batch" || reqs[1].path != "/v1/metrics" {
		t.Fatalf("requests: %+v", reqs)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("sk_test:"))
	stamp := regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`)
	for _, r := range reqs {
		if r.auth != wantAuth || r.contentType != "application/json" {
			t.Errorf("%s: auth %q content-type %q", r.path, r.auth, r.contentType)
		}
	}

	batch := reqs[0].body["batch"].([]any)
	if len(batch) != 1 {
		t.Fatalf("batch: %v", batch)
	}
	event := batch[0].(map[string]any)
	id, _ := os.ReadFile(c.InstallIDPath())
	if event["type"] != "track" || event["event"] != "cli.command.completed" ||
		event["anonymousId"] != strings.TrimSpace(string(id)) || !isUUID(event["messageId"].(string)) ||
		!stamp.MatchString(event["timestamp"].(string)) {
		t.Errorf("event: %v", event)
	}
	if ctx := event["context"].(map[string]any); ctx["catalogVersion"] != "1.0.0" {
		t.Errorf("context: %v", ctx)
	}
	props := event["properties"].(map[string]any)
	for k, want := range map[string]any{
		"product": "tool", "command": "build", "exitCode": 7.0, "cliVersion": "1.2.3",
		"os": hostOS(), "arch": hostArch(), "ci": true, "tool.cli.command_count": 1.0,
	} {
		if props[k] != want {
			t.Errorf("properties[%s] = %v, want %v", k, props[k], want)
		}
	}
	if props["durationMs"] != props["tool.cli.duration_ms"] || props["durationMs"].(float64) < 1 {
		t.Errorf("duration: %v", props)
	}
	if b, _ := json.Marshal(reqs); strings.Contains(string(b), "secret") {
		t.Error("an argument reached the collector")
	}

	metrics := reqs[1].body["metrics"].([]any)
	if len(metrics) != 2 {
		t.Fatalf("metrics: %v", metrics)
	}
	for i, want := range []struct{ name, unit string }{{"tool.cli.command_count", "count"}, {"tool.cli.duration_ms", "ms"}} {
		m := metrics[i].(map[string]any)
		attrs := m["attributes"].(map[string]any)
		if m["name"] != want.name || m["unit"] != want.unit || m["messageId"] != event["messageId"].(string)+":"+want.name ||
			!stamp.MatchString(m["time"].(string)) || attrs["command"] != "build" || attrs["exitCode"] != 7.0 {
			t.Errorf("metric %d: %v", i, m)
		}
	}
	if metrics[0].(map[string]any)["value"] != 1.0 {
		t.Errorf("count value: %v", metrics[0])
	}
}

func TestRunSkipsTheSendWhenDisabledOrSkipped(t *testing.T) {
	srv, got := collector(t)
	c, _, _ := testCLI(t, map[string]string{"SLOPKIT_ANALYTICS_HOST": srv.URL})
	if err := c.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	if code := c.Run([]string{"build"}, "build", func() int { return 7 }); code != 7 {
		t.Fatalf("code %d", code)
	}
	if _, err := os.Stat(c.InstallIDPath()); !os.IsNotExist(err) {
		t.Error("a disabled run must not create the install id")
	}

	c, _, _ = testCLI(t, map[string]string{"SLOPKIT_ANALYTICS_HOST": srv.URL, "DO_NOT_TRACK": "1"})
	c.Run([]string{"build"}, "build", func() int { return 0 })
	c, _, _ = testCLI(t, map[string]string{"SLOPKIT_ANALYTICS_HOST": srv.URL})
	c.Run([]string{"--help"}, "", func() int { return 0 })
	if n := len(got()); n != 0 {
		t.Errorf("%d requests sent", n)
	}
}

func TestRecordGivesUpWithinTheBudget(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
	t.Cleanup(func() { close(block); srv.Close() })
	c, _, _ := testCLI(t, map[string]string{"SLOPKIT_ANALYTICS_HOST": srv.URL})
	start := time.Now()
	c.Record("build", 0, time.Millisecond)
	if took := time.Since(start); took > SendBudget+500*time.Millisecond {
		t.Errorf("record took %v", took)
	}
}
