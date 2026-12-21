// Package telemetry sends anonymous command telemetry for a command-line
// tool. It is a standard-library port of the Rust `slopkit_analytics::cli`
// module (slopkit/analytics, crates/slopkit-analytics/src/cli.rs): the same
// event, properties, metrics, files, notice and opt-outs.
//
// One `cli.command.completed` event per command, with the product name, the
// command path (never its arguments), exit code, duration, tool version, OS
// and architecture, plus two metric points: `<product>.cli.command_count` and
// `<product>.cli.duration_ms`.
//
// Everything here is best-effort: a missing config counts as enabled, a
// read-only data directory is ignored, and the send is bounded by SendBudget,
// so telemetry never changes a command's output or exit code.
//
// Users opt out with DO_NOT_TRACK=1, SLOPKIT_ANALYTICS=off, or
// `enabled = false` in `<config dir>/<product>/analytics.toml`, which
// CLI.Command writes for an `analytics [on|off]` subcommand.
package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	// DefaultHost is the hosted collector.
	DefaultHost = "https://analytics.slopkit.dev"
	// CommandEvent is the event every CLI sends once per command.
	CommandEvent = "cli.command.completed"
	// CatalogVersion is the version of the cli.command.completed property set.
	CatalogVersion = "1.0.0"
	// SendBudget is the total time one command may spend sending telemetry.
	SendBudget = time.Second
)

// Skipped are the arguments that never record: help, version, shell
// completion and the `analytics` opt-out command itself.
var Skipped = []string{
	"--help", "-h", "help", "--version", "-V", "version",
	"completion", "completions", "analytics",
}

// CLI holds the telemetry settings for one command-line tool.
type CLI struct {
	// Product is the lowercase product name, [a-z0-9-]. It names the event's
	// product property, the metric prefix and the config and data directories.
	Product  string
	Version  string
	Host     string
	WriteKey string
	// DisableHint is the command that turns telemetry off, shown in the
	// first-run notice.
	DisableHint string
	// ConfigDir and DataDir replace the platform directories when set (tests).
	ConfigDir, DataDir string
	// Getenv reads the environment; Stdout and Stderr receive output.
	Getenv         func(string) string
	Stdout, Stderr io.Writer
	// Client sends the requests; nil uses a client bounded by SendBudget.
	Client *http.Client
}

// New returns the settings for product. SLOPKIT_ANALYTICS_HOST and
// SLOPKIT_ANALYTICS_WRITE_KEY override the host and key. A nil getenv reads
// the process environment.
func New(product, version, writeKey string, getenv func(string) string) *CLI {
	if getenv == nil {
		getenv = os.Getenv
	}
	c := &CLI{
		Product: product, Version: version,
		DisableHint: product + " analytics off",
		Getenv:      getenv, Stdout: os.Stdout, Stderr: os.Stderr,
	}
	c.Host = strings.TrimRight(firstNonEmpty(c.env("SLOPKIT_ANALYTICS_HOST"), DefaultHost), "/")
	c.WriteKey = firstNonEmpty(c.env("SLOPKIT_ANALYTICS_WRITE_KEY"), writeKey)
	return c
}

// ConfigPath is `<config dir>/<product>/analytics.toml`.
func (c *CLI) ConfigPath() string {
	dir := firstNonEmpty(c.ConfigDir, c.platformConfigDir(), ".")
	return filepath.Join(dir, c.Product, "analytics.toml")
}

// InstallIDPath is `<data dir>/<product>/analytics-install-id`.
func (c *CLI) InstallIDPath() string {
	dir := firstNonEmpty(c.DataDir, c.platformDataDir(), ".")
	return filepath.Join(dir, c.Product, "analytics-install-id")
}

// Enabled is false when the environment or the config file opts out.
func (c *CLI) Enabled() bool { return !c.EnvOptsOut() && c.ConfigEnabled() }

// ConfigEnabled is the config file's `enabled`, true when it is missing or
// unreadable.
func (c *CLI) ConfigEnabled() bool {
	b, err := os.ReadFile(c.ConfigPath())
	if err != nil {
		return true
	}
	enabled, ok := parseEnabled(string(b))
	return !ok || enabled
}

// SetEnabled writes `enabled = <enabled>` to the config file.
func (c *CLI) SetEnabled(enabled bool) error {
	path := c.ConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, fmt.Appendf(nil, "enabled = %t\n", enabled), 0o644)
}

// Command is `<product> analytics [on|off]`: print the setting, or change
// it. An empty action prints it. Returns the exit code.
func (c *CLI) Command(action string) int {
	var enabled bool
	switch action {
	case "":
		enabled = c.Enabled()
	case "on", "off":
		enabled = action == "on"
		if err := c.SetEnabled(enabled); err != nil {
			fmt.Fprintf(c.Stderr, "%s: cannot write %s: %v\n", c.Product, c.ConfigPath(), err)
			return 1
		}
	default:
		fmt.Fprintf(c.Stderr, "usage: %s analytics [on|off]\n", c.Product)
		return 2
	}
	state := "off"
	if enabled {
		state = "on"
	}
	fmt.Fprintf(c.Stdout, "analytics: %s\n", state)
	if action == "" && enabled != c.ConfigEnabled() {
		fmt.Fprintln(c.Stdout, "(turned off by DO_NOT_TRACK or SLOPKIT_ANALYTICS)")
	}
	return 0
}

// NoticeLines is the first-run notice, one line per element.
func (c *CLI) NoticeLines() []string {
	return []string{
		c.Product + ": anonymous telemetry is enabled by default.",
		"Collected: anonymous installation ID; command name; exit code; duration; tool version; OS and architecture; whether it ran in CI.",
		"Never collected: arguments; paths; file contents; environment variables; tokens or secrets; user identity.",
		fmt.Sprintf("Disable with `%s` or DO_NOT_TRACK=1. Aggregates are at %s.", c.DisableHint, DefaultHost),
	}
}

// InstallID reads the installation id, creating it (and printing the notice
// to Stderr) on first use.
func (c *CLI) InstallID() string {
	path := c.InstallIDPath()
	if b, err := os.ReadFile(path); err == nil {
		if existing := strings.TrimSpace(string(b)); isUUID(existing) {
			return existing
		}
	}
	value := newUUID()
	if writePrivate(path, value) == nil {
		for _, line := range c.NoticeLines() {
			fmt.Fprintln(c.Stderr, line)
		}
	}
	return value
}

// Run runs one command and records it, unless args names a skipped command
// or telemetry is off. command is the sanitized command path, such as the
// output of CommandPath. Returns run's exit code.
func (c *CLI) Run(args []string, command string, run func() int) int {
	if ShouldSkip(args) {
		return run()
	}
	enabled := c.Enabled()
	started := time.Now()
	code := run()
	if enabled {
		c.Record(command, code, time.Since(started))
	}
	return code
}

// Record sends one cli.command.completed now, within SendBudget. It does not
// check Enabled.
func (c *CLI) Record(command string, exitCode int, duration time.Duration) {
	event, points := c.Build(c.InstallID(), command, exitCode, duration)
	now := timestamp(time.Now())
	event["timestamp"] = now
	for _, p := range points {
		p["time"] = now
	}
	ctx, cancel := context.WithTimeout(context.Background(), SendBudget)
	defer cancel()
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: SendBudget}
	}
	c.post(ctx, client, "/v1/batch", map[string]any{"batch": []map[string]any{event}})
	c.post(ctx, client, "/v1/metrics", map[string]any{"metrics": points})
}

func (c *CLI) post(ctx context.Context, client *http.Client, path string, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Host+path, bytes.NewReader(b))
	if err != nil {
		return
	}
	req.Header.Set("content-type", "application/json")
	if c.WriteKey != "" {
		req.Header.Set("authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(c.WriteKey+":")))
	}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}

// Build returns the track event and metric points for one command, as the
// JSON objects the collector takes (without timestamps, which Record adds).
func (c *CLI) Build(anonymousID, command string, exitCode int, duration time.Duration) (map[string]any, []map[string]any) {
	durationMs := max(duration.Milliseconds(), 1)
	messageID := newUUID()
	attributes := func() map[string]any {
		return map[string]any{
			"product":    c.Product,
			"command":    command,
			"exitCode":   exitCode,
			"cliVersion": safeVersion(c.Version),
			"os":         hostOS(),
			"arch":       hostArch(),
			"ci":         c.inCI(),
		}
	}
	countMetric := c.Product + ".cli.command_count"
	durationMetric := c.Product + ".cli.duration_ms"
	properties := attributes()
	properties["durationMs"] = durationMs
	properties[countMetric] = 1
	properties[durationMetric] = durationMs

	event := map[string]any{
		"type":        "track",
		"anonymousId": anonymousID,
		"event":       CommandEvent,
		"messageId":   messageID,
		"properties":  properties,
		"context":     map[string]any{"catalogVersion": CatalogVersion},
	}
	point := func(name string, value float64, unit string) map[string]any {
		return map[string]any{
			"name":       name,
			"value":      value,
			"unit":       unit,
			"attributes": attributes(),
			"messageId":  messageID + ":" + name,
		}
	}
	points := []map[string]any{
		point(countMetric, 1, "count"),
		point(durationMetric, float64(durationMs), "ms"),
	}
	return event, points
}

// ShouldSkip is true when args (without the program name) is empty, asks
// for help (--help/-h before any "--"), asks for the version (--version/-V
// before the first word), or starts with a Skipped word. A later --version,
// such as `release --version 1.2.3`, is an option value and still records.
func ShouldSkip(args []string) bool {
	if len(args) == 0 {
		return true
	}
	seenWord := false
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--help" || arg == "-h" {
			return true
		}
		if !seenWord && (arg == "--version" || arg == "-V") {
			return true
		}
		if !seenWord && !strings.HasPrefix(arg, "-") {
			for _, s := range Skipped {
				if arg == s {
					return true
				}
			}
			seenWord = true
		}
	}
	return false
}

// CommandPath is the longest entry of known that args starts with, after
// leading flags, or "" when none matches. Entries are space-separated words
// ("config set"). Arguments are never returned.
func CommandPath(args []string, known []string) string {
	words := args
	for len(words) > 0 && strings.HasPrefix(words[0], "-") {
		words = words[1:]
	}
	best, bestLen := "", 0
	for _, path := range known {
		parts := strings.Split(path, " ")
		if len(parts) <= bestLen || len(words) < len(parts) {
			continue
		}
		match := true
		for i, part := range parts {
			if words[i] != part {
				match = false
				break
			}
		}
		if match {
			best, bestLen = path, len(parts)
		}
	}
	return best
}

func (c *CLI) env(name string) string {
	if v := c.Getenv(name); strings.TrimSpace(v) != "" {
		return v
	}
	return ""
}

func falsy(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "0", "off", "false", "no":
		return true
	}
	return false
}

// EnvOptsOut is true when DO_NOT_TRACK is set to anything but 0/false, or
// SLOPKIT_ANALYTICS is set to 0/off/false/no.
func (c *CLI) EnvOptsOut() bool {
	if v := c.env("DO_NOT_TRACK"); v != "" && !falsy(v) {
		return true
	}
	if v := c.env("SLOPKIT_ANALYTICS"); v != "" && falsy(v) {
		return true
	}
	return false
}

func (c *CLI) inCI() bool {
	v := c.env("CI")
	return v != "" && v != "0" && v != "false"
}

// parseEnabled reads `enabled = true|false` from a TOML-like file; ok is
// false when it is absent.
func parseEnabled(text string) (enabled, ok bool) {
	for _, line := range strings.Split(text, "\n") {
		line, _, _ = strings.Cut(line, "#")
		key, value, found := strings.Cut(strings.TrimSpace(line), "=")
		if !found || strings.TrimSpace(key) != "enabled" {
			continue
		}
		switch strings.TrimSpace(value) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return false, false
}

// isUUID accepts the hyphenated 8-4-4-4-12 hex form only.
func isUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, r := range value {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
				return false
			}
		}
	}
	return true
}

// newUUID is a random (version 4) UUID.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// safeVersion passes semver-looking versions; anything else becomes unknown.
func safeVersion(value string) string {
	ok := value != "" && len(value) <= 64 && value[0] >= '0' && value[0] <= '9'
	for i := 0; ok && i < len(value); i++ {
		b := value[i]
		ok = b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '.' || b == '-' || b == '+'
	}
	if ok {
		return value
	}
	return "unknown"
}

func writePrivate(path, value string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, value)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func (c *CLI) home() string {
	return firstNonEmpty(c.env("HOME"), c.env("USERPROFILE"))
}

func (c *CLI) platformConfigDir() string {
	if runtime.GOOS == "windows" {
		return c.env("APPDATA")
	}
	if dir := c.env("XDG_CONFIG_HOME"); dir != "" {
		return dir
	}
	if home := c.home(); home != "" {
		return filepath.Join(home, ".config")
	}
	return ""
}

func (c *CLI) platformDataDir() string {
	if runtime.GOOS == "windows" {
		return c.env("LOCALAPPDATA")
	}
	if dir := c.env("XDG_DATA_HOME"); dir != "" {
		return dir
	}
	if home := c.home(); home != "" {
		return filepath.Join(home, ".local", "share")
	}
	return ""
}

// hostOS is the Node-style OS name, matching the Rust and TypeScript helpers.
func hostOS() string {
	if runtime.GOOS == "windows" {
		return "win32"
	}
	return runtime.GOOS
}

// hostArch is the Node-style CPU name.
func hostArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x64"
	case "386":
		return "ia32"
	}
	return runtime.GOARCH
}

// timestamp is RFC 3339 UTC with milliseconds, as the Rust client stamps it.
func timestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
