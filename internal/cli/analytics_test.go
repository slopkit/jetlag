package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
	"gitlab.techtailors.net/slopkit/jetlag/internal/telemetry"
)

func TestAnalyticsOffThenShow(t *testing.T) {
	dir := t.TempDir()
	env := map[string]string{"XDG_CONFIG_HOME": filepath.Join(dir, "config"), "XDG_DATA_HOME": filepath.Join(dir, "data")}
	if r := invoke(t, &recorder{}, env, "analytics", "off"); r.code != 0 || r.stdout != "analytics: off\n" {
		t.Fatalf("analytics off: %d %q %q", r.code, r.stdout, r.stderr)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "config", "jetlag", "analytics.toml")); err != nil || string(b) != "enabled = false\n" {
		t.Errorf("config: %q %v", b, err)
	}
	if r := invoke(t, &recorder{}, env, "analytics"); r.code != 0 || r.stdout != "analytics: off\n" {
		t.Errorf("analytics: %d %q", r.code, r.stdout)
	}
	if r := invoke(t, &recorder{}, env, "analytics", "on"); r.code != 0 || r.stdout != "analytics: on\n" {
		t.Errorf("analytics on: %d %q", r.code, r.stdout)
	}
	if r := invoke(t, &recorder{}, env, "analytics", "maybe"); r.code != 2 {
		t.Errorf("analytics maybe: %d", r.code)
	}
	if r := invoke(t, &recorder{}, env, "help"); !strings.Contains(r.stdout, "jetlag analytics [on|off]") {
		t.Error("help does not list analytics")
	}
}

func TestCommandPathsDropArguments(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"shift", "--target", "pid:7", "--offset", "30d"}, "shift"},
		{[]string{"run", "--offset", "1d", "--", "sh", "-c", "secret"}, "run"},
		{[]string{"advance", "1h", "--target", "pid:7"}, "advance"},
		{[]string{"serve", "--listen", "127.0.0.1:0"}, "serve"},
		{[]string{"/some/path"}, ""},
	} {
		if got := telemetry.CommandPath(tc.args, knownPaths); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestMainRecordsTheCommandAndKeepsTheExitCode(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, r.URL.Path+" "+string(b))
		mu.Unlock()
	}))
	defer srv.Close()
	dir := t.TempDir()
	env := map[string]string{
		"SLOPKIT_ANALYTICS_HOST": srv.URL,
		"XDG_CONFIG_HOME":        filepath.Join(dir, "config"),
		"XDG_DATA_HOME":          filepath.Join(dir, "data"),
	}
	var out, errb bytes.Buffer
	e := Env{
		Stdout: &out, Stderr: &errb,
		Getenv:        func(k string) string { return env[k] },
		NewController: func(string, string) control.Controller { return &recorder{result: goodResult()} },
	}
	if code := Main(context.Background(), []string{"status", "--target", "pid:7"}, e); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if code := Main(context.Background(), []string{"bogus"}, e); code != exitUsage {
		t.Fatalf("bogus: code %d", code)
	}
	if code := Main(context.Background(), []string{"version"}, e); code != 0 {
		t.Fatalf("version: code %d", code)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 4 {
		t.Fatalf("%d requests, want 4 (version is not recorded): %q", len(bodies), bodies)
	}
	var batch struct {
		Batch []struct {
			Properties map[string]any `json:"properties"`
		} `json:"batch"`
	}
	for i, want := range map[int]struct {
		command string
		code    float64
	}{0: {"status", 0}, 2: {"", exitUsage}} {
		path, body, _ := strings.Cut(bodies[i], " ")
		if path != "/v1/batch" || json.Unmarshal([]byte(body), &batch) != nil || len(batch.Batch) != 1 {
			t.Fatalf("request %d: %s", i, bodies[i])
		}
		p := batch.Batch[0].Properties
		if p["product"] != "jetlag" || p["command"] != want.command || p["exitCode"] != want.code {
			t.Errorf("request %d properties: %v", i, p)
		}
	}
	if strings.Contains(strings.Join(bodies, ""), "pid:7") || strings.Contains(strings.Join(bodies, ""), "bogus") {
		t.Error("an argument reached the collector")
	}
	if !strings.Contains(errb.String(), "jetlag: anonymous telemetry is enabled by default.") {
		t.Errorf("no first-run notice: %q", errb.String())
	}
}
