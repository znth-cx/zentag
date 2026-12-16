package testutil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/znth-cx/zentag/internal/testutil/tools"
)

// The CLI runs as a real subprocess built once per test binary, not in-process
// through cobra: cmd/cli keeps flag values in package globals (jsonOutput,
// cleanFlag, cfg) that leak between Execute calls, os.Exit/TTY detection would
// differ, and a subprocess lets each run get its own HOME/APPDATA, config and
// proxy environment. It is also exactly what users and CI run.
var (
	buildOnce sync.Once
	buildBin  string
	buildDir  string
	buildErr  error
)

// CLIBinary builds ./cmd/cli once (go build caches, so this is cheap) into a
// private temp dir and returns the binary path. Main removes it at exit.
func CLIBinary(t testing.TB) string {
	t.Helper()
	buildOnce.Do(func() {
		root, err := tools.RepoRoot()
		if err != nil {
			buildErr = err
			return
		}
		gobin, err := goTool()
		if err != nil {
			buildErr = err
			return
		}
		buildDir, err = os.MkdirTemp("", "zentag-e2e-bin-")
		if err != nil {
			buildErr = err
			return
		}
		name := "zentag"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		buildBin = filepath.Join(buildDir, name)
		cmd := exec.Command(gobin, "build", "-o", buildBin, "./cmd/cli")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("go build ./cmd/cli: %w\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatalf("build zentag CLI: %v", buildErr)
	}
	return buildBin
}

func goTool() (string, error) {
	if p := filepath.Join(runtime.GOROOT(), "bin", "go"); fileExists(p) || fileExists(p+".exe") {
		return p, nil
	}
	return tools.Find(tools.Go)
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// Main runs the tests and removes the built CLI afterwards. Use it from TestMain.
func Main(m *testing.M) {
	code := m.Run()
	if buildDir != "" {
		_ = os.RemoveAll(buildDir)
	}
	os.Exit(code)
}

// CLI is one isolated zentag environment: its own home/config dirs, config
// file, output_dir and session_dir, and no network.
type CLI struct {
	Bin        string
	Home       string
	Config     string
	OutputDir  string
	SessionDir string
	Env        []string // extra KEY=VALUE entries
	Stdin      string   // fed to the process (default: empty, i.e. EOF)
	Timeout    time.Duration
}

// NewCLI prepares an isolated environment under t.TempDir().
func NewCLI(t testing.TB) *CLI {
	t.Helper()
	base := t.TempDir()
	c := &CLI{
		Bin:        CLIBinary(t),
		Home:       filepath.Join(base, "home"),
		Config:     filepath.Join(base, "zentag.yaml"),
		OutputDir:  filepath.Join(base, "out"),
		SessionDir: filepath.Join(base, "sessions"),
		Timeout:    10 * time.Minute,
	}
	for _, d := range []string{c.Home, c.OutputDir, c.SessionDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c.WriteConfig(t, nil)
	return c
}

// WriteConfig writes the config file: the isolated dirs, tool paths as resolved
// here (so FFMPEG/FFPROBE/MEDIAINFO overrides reach the CLI), plus extra keys.
func (c *CLI) WriteConfig(t testing.TB, extra map[string]string) {
	t.Helper()
	var b strings.Builder
	kv := func(k, v string) { fmt.Fprintf(&b, "%s: %q\n", k, v) }
	kv("output_dir", filepath.ToSlash(c.OutputDir))
	kv("session_dir", filepath.ToSlash(c.SessionDir))
	for key, tool := range map[string]string{"ffmpeg_path": tools.FFmpeg, "ffprobe_path": tools.FFprobe, "mediainfo_path": tools.MediaInfo} {
		if p, err := tools.Find(tool); err == nil {
			kv(key, filepath.ToSlash(p))
		}
	}
	for k, v := range extra {
		fmt.Fprintf(&b, "%s: %s\n", k, v)
	}
	if err := os.WriteFile(c.Config, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Result is one CLI invocation.
type Result struct {
	Args     []string
	Stdout   string
	Stderr   string
	ExitCode int
	Duration time.Duration
}

// String summarises the run for failure messages.
func (r *Result) String() string {
	return fmt.Sprintf("zentag %s\nexit %d after %s\n--- stdout\n%s\n--- stderr\n%s",
		strings.Join(r.Args, " "), r.ExitCode, r.Duration.Round(time.Millisecond), tail(r.Stdout, 4000), tail(r.Stderr, 4000))
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

// noNetworkEnv makes any HTTP client honouring the proxy env fail fast, so an
// e2e run never reaches audnexus or a cover URL. ZENTAG_OFFLINE also turns
// zentag's own lookups off.
var noNetworkEnv = []string{
	"HTTP_PROXY=http://127.0.0.1:9", "HTTPS_PROXY=http://127.0.0.1:9", "NO_PROXY=", "ALL_PROXY=http://127.0.0.1:9",
	"http_proxy=http://127.0.0.1:9", "https_proxy=http://127.0.0.1:9", "no_proxy=",
	"ZENTAG_OFFLINE=1",
}

// Run executes zentag --config <cfg> args... with stdin closed.
func (c *CLI) Run(t testing.TB, args ...string) *Result {
	t.Helper()
	return c.RunIn(t, "", args...)
}

// RunIn is Run with a working directory.
func (c *CLI) RunIn(t testing.TB, dir string, args ...string) *Result {
	t.Helper()
	full := append([]string{"--config", c.Config}, args...)
	ctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Bin, full...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(c.Stdin)
	env := os.Environ()
	env = append(env,
		"HOME="+c.Home, "USERPROFILE="+c.Home,
		"APPDATA="+filepath.Join(c.Home, "AppData", "Roaming"), "LOCALAPPDATA="+filepath.Join(c.Home, "AppData", "Local"),
		"XDG_CONFIG_HOME="+filepath.Join(c.Home, ".config"), "XDG_CACHE_HOME="+filepath.Join(c.Home, ".cache"),
		"NO_COLOR=1",
	)
	env = append(env, noNetworkEnv...)
	cmd.Env = append(env, c.Env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	err := cmd.Run()
	r := &Result{Args: full, Stdout: stdout.String(), Stderr: stderr.String(), Duration: time.Since(start)}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		r.ExitCode = ee.ExitCode()
	case ctx.Err() != nil:
		t.Fatalf("zentag %s: timed out after %s\n%s", strings.Join(args, " "), c.Timeout, r)
	default:
		t.Fatalf("zentag %s: %v", strings.Join(args, " "), err)
	}
	t.Logf("zentag %s -> exit %d (%s)", strings.Join(args, " "), r.ExitCode, r.Duration.Round(time.Millisecond))
	return r
}

// RunCLI runs zentag once in a fresh isolated environment.
func RunCLI(t testing.TB, args ...string) *Result {
	t.Helper()
	return NewCLI(t).Run(t, args...)
}
