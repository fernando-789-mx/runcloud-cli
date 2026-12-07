package config

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fernando-789-mx/runcloud-cli/internal/catalog"
)

func write(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestMissingFileIsReadOnly(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "nope.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Exists || cfg.MaxRisk != catalog.Read || !cfg.DestructivePrompt || cfg.BaseURL != DefaultBaseURL || len(cfg.Servers) != 0 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}

func TestEmptyFileIsReadOnly(t *testing.T) {
	cfg, err := Load(write(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Exists || cfg.MaxRisk != catalog.Read || !cfg.DestructivePrompt {
		t.Fatalf("unexpected: %+v", cfg)
	}
}

func TestFullFile(t *testing.T) {
	cfg, err := Load(write(t, `
max_risk = "Destructive"
servers = [12, "34"]
allow_global = true
destructive_prompt = false
token_command = "echo abc"
base_url = "https://example.test/api/v3/"
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxRisk != catalog.Destructive || strings.Join(cfg.Servers, ",") != "12,34" || !cfg.AllowGlobal ||
		cfg.DestructivePrompt || cfg.TokenCommand != "echo abc" || cfg.BaseURL != "https://example.test/api/v3" {
		t.Fatalf("unexpected: %+v", cfg)
	}
}

func TestBadFilesAreErrors(t *testing.T) {
	cases := map[string]string{
		"unknown risk":       `max_risk = "admin"`,
		"empty risk":         `max_risk = ""`,
		"unknown key":        "max_risk = \"read\"\nmax_rsik = \"destructive\"",
		"unknown table":      "[profiles.admin]\nmax_risk = \"destructive\"",
		"syntax":             `max_risk = `,
		"plain http":         `base_url = "http://example.test"`,
		"lookalike host":     `base_url = "http://localhost.evil.test"`,
		"lookalike host 2":   `base_url = "http://127.0.0.1.evil.test"`,
		"credentials in url": `base_url = "https://user:pw@example.test"`,
		"query in url":       `base_url = "https://example.test/?x=1"`,
		"no scheme":          `base_url = "example.test/api"`,
		"empty servers list": `servers = []`,
		"bad server id":      `servers = [1.5]`,
		"blank server id":    `servers = [" "]`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(write(t, content)); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestToken(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	cfg := Defaults("/x/config.toml")
	if _, err := cfg.Token(env(nil)); err == nil {
		t.Error("no token source must be an error")
	}
	if got, _ := cfg.Token(env(map[string]string{TokenEnv: "  tok-env \n"})); got != "tok-env" {
		t.Errorf("env token: %q", got)
	}
	cfg.TokenCommand = "printf 'tok-cmd\\n'"
	if got, err := cfg.Token(env(nil)); err != nil || got != "tok-cmd" {
		t.Errorf("command token: %q %v", got, err)
	}
	if got, _ := cfg.Token(env(map[string]string{TokenEnv: "tok-env"})); got != "tok-env" {
		t.Errorf("env must win over token_command, got %q", got)
	}
	cfg.TokenCommand = "exit 3"
	if _, err := cfg.Token(env(nil)); err == nil {
		t.Error("failing token_command must be an error")
	}
	cfg.TokenCommand = "true"
	if _, err := cfg.Token(env(nil)); err == nil {
		t.Error("empty token_command output must be an error")
	}
}

// The policy file must not be relocatable through the environment.
//
// The lookup is cached per process and the standard library caches too, so
// each case runs in a fresh process: this test binary, re-executed with HOME
// pointing at a directory that holds a permissive config. Run it under
// "-tags osusergo" as well; that build is the one where the standard library
// would follow HOME.
func TestDefaultPathIgnoresEnvironment(t *testing.T) {
	if os.Getenv("RUNCLOUD_TEST_PRINT_DEFAULT_PATH") == "1" {
		p, err := DefaultPath()
		fmt.Printf("PATH=%s\nERR=%v\n", p, err)
		return
	}
	lookup := func(home string) (path string, failed bool) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestDefaultPathIgnoresEnvironment$")
		cmd.Env = []string{"RUNCLOUD_TEST_PRINT_DEFAULT_PATH=1", "HOME=" + home, "XDG_CONFIG_HOME=" + home, "USER=someone-else", "LOGNAME=someone-else", "PATH=" + os.Getenv("PATH")}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("helper process: %v\n%s", err, out)
		}
		for _, line := range strings.Split(string(out), "\n") {
			if v, ok := strings.CutPrefix(line, "PATH="); ok {
				path = v
			}
			if v, ok := strings.CutPrefix(line, "ERR="); ok {
				failed = v != "<nil>"
			}
		}
		return path, failed
	}

	evilA, evilB := t.TempDir(), t.TempDir()
	pathA, failedA := lookup(evilA)
	pathB, failedB := lookup(evilB)
	for home, got := range map[string]string{evilA: pathA, evilB: pathB} {
		if strings.HasPrefix(got, home) {
			t.Fatalf("config path %s follows HOME=%s", got, home)
		}
	}
	if pathA != pathB || failedA != failedB {
		t.Fatalf("result depends on HOME: %q (failed=%v) vs %q (failed=%v)", pathA, failedA, pathB, failedB)
	}
	if !failedA && !strings.HasSuffix(pathA, filepath.Join(".config", "runcloud", "config.toml")) {
		t.Fatalf("unexpected path %q", pathA)
	}
	t.Logf("resolved path: %q, lookup failed (read-only fallback): %v", pathA, failedA)
}

func TestPasswdHome(t *testing.T) {
	file := filepath.Join(t.TempDir(), "passwd")
	os.WriteFile(file, []byte("# comment:x:501:20::/evil:/bin/sh\nroot:*:0:0:System Administrator:/var/root:/bin/sh\nrel:x:502:20::relative:/bin/sh\nshort:x:503\ndev:x:1000:1000:Dev,,,:/home/dev:/bin/bash\n"), 0o600)
	for uid, want := range map[string]string{"0": "/var/root", "1000": "/home/dev", "501": "", "502": "", "503": "", "100": "", "": ""} {
		got, ok := passwdHome(file, uid)
		if got != want || ok != (want != "") {
			t.Errorf("uid %q: got %q %v, want %q", uid, got, ok, want)
		}
	}
	if _, ok := passwdHome(filepath.Join(t.TempDir(), "missing"), "0"); ok {
		t.Error("missing file must not match")
	}
}
