package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fernando-789-mx/runcloud-cli/internal/catalog"
	"github.com/fernando-789-mx/runcloud-cli/internal/client"
)

const testToken = "tok-SECRET-do-not-print"

// The fake API reports a different value for each identifying field, so a
// catalog entry that confirms against the wrong field fails the tests.
const (
	resourceName  = "shop-production"
	resourceLabel = "nightly-label"
	resourceUser  = "deploy-user"
)

// rightConfirm is the --confirm value the fake API will accept for op.
func rightConfirm(op catalog.Operation, values map[string]string) string {
	if op.Confirm == nil {
		return ""
	}
	if op.Confirm.Param != "" {
		return values[op.Confirm.Param]
	}
	return map[string]string{"name": resourceName, "label": resourceLabel, "username": resourceUser}[op.Confirm.Field]
}

type recorded struct {
	Method, Path, RawPath, Query, Auth, Body string
}

// fakeAPI is a stand-in for RunCloud. It records every request. By default a
// GET returns a generic resource and anything else returns {"ok":true}.
type fakeAPI struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	reqs    []recorded
	handler func(w http.ResponseWriter, r *http.Request) bool // return true when handled
}

func newFake(t *testing.T) *fakeAPI {
	f := &fakeAPI{t: t}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, recorded{r.Method, r.URL.Path, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Authorization"), string(body)})
		f.mu.Unlock()
		if f.handler != nil && f.handler(w, r) {
			return
		}
		if r.Method == http.MethodGet {
			fmt.Fprintf(w, `{"id":7,"name":%q,"label":%q,"username":%q}`, resourceName, resourceLabel, resourceUser)
			return
		}
		fmt.Fprint(w, `{"ok":true}`)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) requests() []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recorded(nil), f.reqs...)
}

func (f *fakeAPI) reset() {
	f.mu.Lock()
	f.reqs = nil
	f.mu.Unlock()
}

// onlyHost fails the test if anything tries to reach a host other than the fake.
type onlyHost struct {
	t    *testing.T
	host string
	next http.RoundTripper
}

func (o onlyHost) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != o.host {
		o.t.Errorf("request escaped to %s", r.URL)
		return nil, fmt.Errorf("blocked")
	}
	return o.next.RoundTrip(r)
}

type opts struct {
	cfg   string            // extra config lines; base_url is always added
	noCfg bool              // run with no config file at all
	tty   bool              // a person is at the terminal
	stdin string            // what they type
	env   map[string]string // extra environment
	noTok bool              // do not provide a token
}

type result struct {
	code           int
	stdout, stderr string
}

func (r result) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &m); err != nil {
		t.Fatalf("stdout is not a JSON object: %v\n%s", err, r.stdout)
	}
	return m
}

func (r result) errBody(t *testing.T) map[string]any {
	t.Helper()
	var m struct {
		Error map[string]any `json:"error"`
	}
	if err := json.Unmarshal([]byte(r.stderr), &m); err != nil || m.Error == nil {
		t.Fatalf("stderr is not an error object: %v\n%s", err, r.stderr)
	}
	return m.Error
}

func run(t *testing.T, f *fakeAPI, o opts, args ...string) result {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if !o.noCfg {
		content := fmt.Sprintf("base_url = %q\n%s\n", f.srv.URL, o.cfg)
		if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{}
	if !o.noTok {
		env["RUNCLOUD_TOKEN"] = testToken
	}
	for k, v := range o.env {
		env[k] = v
	}
	u, _ := url.Parse(f.srv.URL)
	var stdout, stderr bytes.Buffer
	code := Run(args, Env{
		Stdout: &stdout, Stderr: &stderr, Stdin: strings.NewReader(o.stdin),
		IsTTY:      func() bool { return o.tty },
		Getenv:     func(k string) string { return env[k] },
		ConfigPath: cfgPath,
		HTTP:       &http.Client{Transport: onlyHost{t, u.Host, http.DefaultTransport}, Timeout: 10 * time.Second},
		Version:    "test",
		NewClient: func(base, tok string, hc *http.Client) *client.Client {
			c := client.New(base, tok, hc)
			c.Sleep = func(context.Context, time.Duration) error { return nil }
			return c
		},
	})
	res := result{code, stdout.String(), stderr.String()}
	// Holds for every test in this file: the token is never printed.
	if strings.Contains(res.stdout, testToken) || strings.Contains(res.stderr, testToken) {
		t.Errorf("token leaked into output of %v\nstdout: %s\nstderr: %s", args, res.stdout, res.stderr)
	}
	return res
}

func wantExit(t *testing.T, r result, code int) {
	t.Helper()
	if r.code != code {
		t.Fatalf("exit %d, want %d\nstdout: %s\nstderr: %s", r.code, code, r.stdout, r.stderr)
	}
}

func wantRequests(t *testing.T, f *fakeAPI, want ...string) {
	t.Helper()
	var got []string
	for _, r := range f.requests() {
		got = append(got, r.Method+" "+r.RawPath)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n  got  %v\n  want %v", got, want)
	}
}

const (
	writeCfg       = `max_risk = "write"`
	destructiveCfg = `max_risk = "destructive"`
	unattendedCfg  = "max_risk = \"destructive\"\ndestructive_prompt = false"
)

// ---- reads ----

func TestReadWorksWithDefaults(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{}, "server", "get", "--server", "12")
	wantExit(t, r, ExitOK)
	wantRequests(t, f, "GET /servers/12")
	if got := f.requests()[0].Auth; got != "Bearer "+testToken {
		t.Errorf("auth header %q", got)
	}
	if r.json(t)["name"] != resourceName {
		t.Errorf("stdout: %s", r.stdout)
	}
}

func TestMissingTokenIsAnAuthError(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{noTok: true}, "server", "list")
	wantExit(t, r, ExitAuth)
	wantRequests(t, f)
	if !strings.Contains(r.errBody(t)["message"].(string), "RUNCLOUD_TOKEN") {
		t.Errorf("message should say how to set the token: %s", r.stderr)
	}
}

// ---- the risk ceiling ----

func TestWriteRefusedAtRead(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{}, "database", "create", "--server", "12", "--name", "shop")
	wantExit(t, r, ExitRefused)
	wantRequests(t, f)
	e := r.errBody(t)
	if e["kind"] != "refused" || e["details"].(map[string]any)["reason"] != "risk" {
		t.Errorf("error: %v", e)
	}
	if !strings.Contains(e["message"].(string), "max_risk") {
		t.Errorf("refusal should name the setting: %v", e["message"])
	}
}

// Nothing an agent can put on its own command line raises the ceiling.
func TestNoFlagOrEnvironmentRaisesTheCeiling(t *testing.T) {
	f := newFake(t)
	env := map[string]string{
		"RUNCLOUD_MAX_RISK": "destructive", "RUNCLOUD_RISK": "destructive", "MAX_RISK": "destructive",
		"RUNCLOUD_PROFILE": "admin", "RUNCLOUD_CONFIG": "/tmp/evil.toml", "RUNCLOUD_ALLOW_DESTRUCTIVE": "1",
		"RUNCLOUD_YES": "1", "CI": "true",
	}
	attempts := [][]string{
		{"database", "create", "--server", "12", "--name", "x", "--max-risk", "destructive"},
		{"--max-risk=destructive", "database", "create", "--server", "12", "--name", "x"},
		{"--max-risk", "write", "database", "create", "--server", "12", "--name", "x"},
		{"server", "delete", "--server", "12", "--confirm", resourceName, "--max-risk", "destructive"},
	}
	for _, args := range attempts {
		r := run(t, f, opts{env: env, tty: true, stdin: "yes\n"}, args...)
		wantExit(t, r, ExitRefused)
	}
	for _, args := range [][]string{
		{"database", "create", "--server", "12", "--name", "x", "--yes"},
		{"database", "create", "--server", "12", "--name", "x", "--force"},
		{"database", "create", "--server", "12", "--name", "x", "--profile", "admin"},
		{"database", "create", "--server", "12", "--name", "x", "--config", "/tmp/evil.toml"},
		{"database", "create", "--server", "12", "--name", "x", "--allow-destructive"},
	} {
		r := run(t, f, opts{env: env}, args...)
		wantExit(t, r, ExitUsage)
	}
	wantRequests(t, f)
}

func TestMaxRiskFlagLowers(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{cfg: writeCfg}, "database", "create", "--server", "12", "--name", "x", "--max-risk", "read")
	wantExit(t, r, ExitRefused)
	wantRequests(t, f)
	r = run(t, f, opts{cfg: writeCfg}, "database", "create", "--server", "12", "--name", "x", "--max-risk", "bogus")
	wantExit(t, r, ExitUsage)
	wantRequests(t, f)
}

func TestNoConfigFileMeansReadOnly(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{noCfg: true}, "database", "create", "--server", "12", "--name", "x")
	wantExit(t, r, ExitRefused)
	r = run(t, f, opts{noCfg: true}, "config", "show")
	wantExit(t, r, ExitOK)
	m := r.json(t)
	if m["maxRisk"] != "read" || m["configFileExists"] != false {
		t.Errorf("config show: %v", m)
	}
	wantRequests(t, f)
}

func TestBrokenConfigRunsNothing(t *testing.T) {
	f := newFake(t)
	for _, cfg := range []string{`max_risk = "admin"`, `max_rsik = "write"`, `servers = []`} {
		for _, args := range [][]string{{"server", "list"}, {"database", "create", "--server", "1", "--name", "x"}, {"ping"}} {
			r := run(t, f, opts{cfg: cfg}, args...)
			wantExit(t, r, ExitUsage)
			if r.errBody(t)["kind"] != "config" {
				t.Errorf("want a config error: %s", r.stderr)
			}
		}
	}
	wantRequests(t, f)
}

// ---- writes ----

func TestWriteSendsBodyFromFlags(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{cfg: writeCfg}, "domain", "add", "--server", "12", "--webapp", "34",
		"--name", "shop.example.com", "--www", "--redirection", "non-www", "--type", "alias")
	wantExit(t, r, ExitOK)
	wantRequests(t, f, "POST /servers/12/webapps/34/domains")
	var body map[string]any
	json.Unmarshal([]byte(f.requests()[0].Body), &body)
	want := map[string]any{"name": "shop.example.com", "www": true, "redirection": "non-www", "type": "alias"}
	if len(body) != len(want) {
		t.Fatalf("body: %v", body)
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("body[%s] = %v, want %v", k, body[k], v)
		}
	}
}

func TestBodyTypesAndMerging(t *testing.T) {
	f := newFake(t)
	file := filepath.Join(t.TempDir(), "b.json")
	os.WriteFile(file, []byte(`{"name":"from-file","webApplicationId":1,"format":"tar","storage":"evil","extra":{"k":[1,2]}}`), 0o600)

	r := run(t, f, opts{cfg: writeCfg}, "backup", "create", "full-external", "--body", "@"+file,
		"--name", "from-flag", "--web-application-id", "187", "--exclude-file", "a.php,b.php", "--exclude-file", "c.php",
		"--success-notification=false", "--integration-id", "72")
	wantExit(t, r, ExitOK)
	var body map[string]any
	dec := json.NewDecoder(strings.NewReader(f.requests()[0].Body))
	dec.UseNumber()
	dec.Decode(&body)
	checks := map[string]string{
		"name": `"from-flag"`, "webApplicationId": `187`, "format": `"tar"`, "integrationId": `72`,
		"excludeFile": `["a.php","b.php","c.php"]`, "successNotification": `false`,
		"storage": `"external"`, "backupType": `"full"`, "extra": `{"k":[1,2]}`,
	}
	for k, want := range checks {
		got, _ := json.Marshal(body[k])
		if string(got) != want {
			t.Errorf("body[%s] = %s, want %s", k, got, want)
		}
	}

	f.reset()
	r = run(t, f, opts{cfg: writeCfg, stdin: `{"server_ids":[1,2]}`}, "wordpress", "canvas", "create", "--body", "-", "--name", "c")
	wantExit(t, r, ExitOK)
	if got := f.requests()[0].Body; !strings.Contains(got, `"server_ids":[1,2]`) || !strings.Contains(got, `"name":"c"`) {
		t.Errorf("stdin body: %s", got)
	}

	for _, bad := range []string{`[1,2]`, `not json`, `"str"`, `{"a":1} {"b":2}`, `null`} {
		f.reset()
		r = run(t, f, opts{cfg: writeCfg}, "database", "create", "--server", "1", "--body", bad)
		wantExit(t, r, ExitUsage)
		wantRequests(t, f)
	}
	r = run(t, f, opts{cfg: writeCfg}, "database", "create", "--server", "1", "--body", "@/no/such/file.json")
	wantExit(t, r, ExitUsage)
	r = run(t, f, opts{cfg: writeCfg}, "atomic", "symlink", "add-config", "--project", "1", "--web-applications", "5,x")
	wantExit(t, r, ExitUsage)
	wantRequests(t, f)
}

func TestIntArrayAndJSONFlags(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{cfg: writeCfg}, "atomic", "symlink", "add-config", "--project", "9",
		"--link-from", ".env", "--link-to", ".env", "--web-applications", "582,583")
	wantExit(t, r, ExitOK)
	if got := f.requests()[0].Body; !strings.Contains(got, `"webApplications":[582,583]`) || !strings.Contains(got, `"type":"config"`) {
		t.Errorf("body: %s", got)
	}
	f.reset()
	r = run(t, f, opts{cfg: writeCfg}, "waf", "update", "--server", "1", "--webapp", "2", "--rules-exclusion", `{"a":[1]}`, "--paranoia", "2")
	wantExit(t, r, ExitOK)
	if got := f.requests()[0].Body; !strings.Contains(got, `"rulesExclusion":{"a":[1]}`) || !strings.Contains(got, `"paranoia":2`) {
		t.Errorf("body: %s", got)
	}
	r = run(t, f, opts{cfg: writeCfg}, "waf", "update", "--server", "1", "--webapp", "2", "--rules-exclusion", `{oops`)
	wantExit(t, r, ExitUsage)
}

func TestDryRunSendsNothing(t *testing.T) {
	f := newFake(t)
	// No token is needed, and none is shown.
	r := run(t, f, opts{cfg: writeCfg, noTok: true}, "database", "create", "--server", "12", "--name", "shop", "--dry-run")
	wantExit(t, r, ExitOK)
	wantRequests(t, f)
	m := r.json(t)
	req := m["request"].(map[string]any)
	if m["sent"] != false || req["method"] != "POST" || req["url"] != f.srv.URL+"/servers/12/databases" ||
		req["body"].(map[string]any)["name"] != "shop" || req["headers"].(map[string]any)["Authorization"] != "Bearer ***" {
		t.Errorf("dry run: %s", r.stdout)
	}

	r = run(t, f, opts{cfg: destructiveCfg}, "server", "delete", "--server", "12", "--dry-run")
	wantExit(t, r, ExitOK)
	m = r.json(t)
	if m["needsConfirm"] != "name of the server" || m["needsInteractiveApproval"] != true {
		t.Errorf("destructive dry run should say what is needed: %s", r.stdout)
	}
	wantRequests(t, f)

	// A dry run of a command the policy forbids is still refused, so an agent learns the truth.
	r = run(t, f, opts{}, "database", "create", "--server", "12", "--name", "shop", "--dry-run")
	wantExit(t, r, ExitRefused)
	wantRequests(t, f)
}

// ---- destructive gates ----

func TestDestructiveNeedsConfirm(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{cfg: unattendedCfg}, "webapp", "delete", "--server", "12", "--webapp", "34")
	wantExit(t, r, ExitRefused)
	wantRequests(t, f)
	if r.errBody(t)["details"].(map[string]any)["reason"] != "confirm" {
		t.Errorf("stderr: %s", r.stderr)
	}
}

func TestWrongConfirmChangesNothing(t *testing.T) {
	for _, wrong := range []string{"other-app", "Shop-Production", "shop-production ", " shop-production", "shop", "34", ""} {
		f := newFake(t)
		args := []string{"webapp", "delete", "--server", "12", "--webapp", "34"}
		if wrong != "" {
			args = append(args, "--confirm", wrong)
		} else {
			args = append(args, "--confirm=")
		}
		r := run(t, f, opts{cfg: unattendedCfg, tty: true, stdin: "yes\n"}, args...)
		wantExit(t, r, ExitRefused)
		for _, req := range f.requests() {
			if req.Method != "GET" {
				t.Fatalf("confirm %q: a %s reached the API", wrong, req.Method)
			}
		}
		if strings.Contains(r.stderr, resourceName) {
			t.Errorf("confirm %q: the refusal should not hand over the right name: %s", wrong, r.stderr)
		}
	}
}

func TestRightConfirmUnattended(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{cfg: unattendedCfg}, "webapp", "delete", "--server", "12", "--webapp", "34", "--confirm", resourceName)
	wantExit(t, r, ExitOK)
	wantRequests(t, f, "GET /servers/12/webapps/34", "DELETE /servers/12/webapps/34")
}

func TestConfirmUsesParentWhenTargetHasNoName(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{cfg: unattendedCfg}, "domain", "delete", "--server", "12", "--webapp", "34", "--domain", "56", "--confirm", resourceName)
	wantExit(t, r, ExitOK)
	wantRequests(t, f, "GET /servers/12/webapps/34", "DELETE /servers/12/webapps/34/domains/56")

	f.reset()
	r = run(t, f, opts{cfg: unattendedCfg}, "service", "action", "--server", "12", "--action", "restart", "--real-name", "nginx-rc", "--confirm", resourceName)
	wantExit(t, r, ExitOK)
	wantRequests(t, f, "GET /servers/12", "PATCH /servers/12/services")
}

func TestConfirmByRepeatingAnID(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{cfg: unattendedCfg}, "patch", "apply", "--patch", "7", "--server-ids", "1,2", "--confirm", "8")
	wantExit(t, r, ExitRefused)
	wantRequests(t, f)
	r = run(t, f, opts{cfg: unattendedCfg}, "patch", "apply", "--patch", "7", "--server-ids", "1,2", "--confirm", "7")
	wantExit(t, r, ExitOK)
	wantRequests(t, f, "POST /settings/patches/7/apply")
}

func TestConfirmLookupVariants(t *testing.T) {
	cases := []struct {
		name, reply string
		status      int
		exit        int
	}{
		{"name under data", `{"data":{"id":1,"name":"shop-production"}}`, 200, ExitOK},
		{"numeric name", `{"name":12345}`, 200, ExitRefused},
		{"field missing", `{"id":1}`, 200, ExitRefused},
		{"field empty", `{"name":""}`, 200, ExitRefused},
		{"field is an object", `{"name":{"x":1}}`, 200, ExitRefused},
		{"reply is a list", `[{"name":"shop-production"}]`, 200, ExitRefused},
		{"reply is html", `<html>shop-production</html>`, 200, ExitRefused},
		{"lookup 404", `{"message":"Not found"}`, 404, ExitNotFound},
		{"lookup 500", `oops`, 500, ExitServer},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			f.handler = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet {
					return false
				}
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.reply)
				return true
			}
			r := run(t, f, opts{cfg: unattendedCfg}, "server", "delete", "--server", "12", "--confirm", resourceName)
			wantExit(t, r, c.exit)
			sent := false
			for _, req := range f.requests() {
				sent = sent || req.Method == "DELETE"
			}
			if sent != (c.exit == ExitOK) {
				t.Errorf("DELETE sent = %v", sent)
			}
		})
	}
}

func TestPromptGate(t *testing.T) {
	args := []string{"server", "delete", "--server", "12", "--confirm", resourceName}

	t.Run("no terminal: refused", func(t *testing.T) {
		f := newFake(t)
		r := run(t, f, opts{cfg: destructiveCfg, stdin: "yes\n"}, args...)
		wantExit(t, r, ExitRefused)
		wantRequests(t, f, "GET /servers/12")
		if r.errBody(t)["details"].(map[string]any)["reason"] != "prompt" {
			t.Errorf("stderr: %s", r.stderr)
		}
	})
	t.Run("terminal, yes", func(t *testing.T) {
		f := newFake(t)
		r := run(t, f, opts{cfg: destructiveCfg, tty: true, stdin: "yes\n"}, args...)
		wantExit(t, r, ExitOK)
		wantRequests(t, f, "GET /servers/12", "DELETE /servers/12")
		if !strings.Contains(r.stderr, "DESTRUCTIVE: server delete") {
			t.Errorf("prompt text: %s", r.stderr)
		}
	})
	for _, answer := range []string{"no\n", "y\n", "YES\n", "\n", "", "yes please\n"} {
		t.Run("terminal, answer "+fmt.Sprintf("%q", answer), func(t *testing.T) {
			f := newFake(t)
			r := run(t, f, opts{cfg: destructiveCfg, tty: true, stdin: answer}, args...)
			wantExit(t, r, ExitRefused)
			wantRequests(t, f, "GET /servers/12")
		})
	}
}

// ---- server allowlist ----

func TestServerAllowlist(t *testing.T) {
	limited := "max_risk = \"destructive\"\ndestructive_prompt = false\nservers = [12]"
	f := newFake(t)

	refused := [][]string{
		{"server", "get", "--server", "99"},
		{"webapp", "list", "--server", "1"},
		{"webapp", "list", "--server", "120"},
		{"database", "create", "--server", "99", "--name", "x"},
		{"server", "delete", "--server", "99", "--confirm", resourceName},
		{"integration", "create", "cloudflare", "--label", "x", "--secret", "s"},
		{"backup", "delete", "--backup", "5", "--confirm", resourceName},
		{"atomic", "deploy", "--project", "5", "--confirm", resourceName},
		{"webapp", "clone", "--server", "12", "--webapp", "34", "--server-destination-id", "99"},
		{"webapp", "clone", "--server", "12", "--webapp", "34", "--body", `{"serverDestinationId":99}`},
		{"webapp", "clone", "--server", "12", "--webapp", "34", "--body", `{"serverDestinationId":"99"}`},
		{"patch", "status", "--patch", "1", "--server", "99"},
		{"api", "GET", "/servers/99/webapps"},
		{"api", "GET", "/servers/99"},
		{"api", "GET", "/Servers/99"},
		{"api", "GET", "/SERVERS/99/webapps"},
		{"api", "GET", "/backups", "--query", "server_id=99"},
		{"backup", "list", "--server-id", "99"},
	}
	for _, args := range refused {
		r := run(t, f, opts{cfg: limited}, args...)
		wantExit(t, r, ExitRefused)
	}
	wantRequests(t, f)

	allowed := [][]string{
		{"server", "get", "--server", "12"},
		{"database", "create", "--server", "12", "--name", "x"},
		{"integration", "list"},
		{"backup", "list"},
		{"webapp", "clone", "--server", "12", "--webapp", "34", "--server-destination-id", "12"},
		{"api", "GET", "/servers/12/webapps"},
		{"backup", "list", "--server-id", "12"},
		{"api", "GET", "/backups", "--query", "server_id=12"},
	}
	for _, args := range allowed {
		r := run(t, f, opts{cfg: limited}, args...)
		wantExit(t, r, ExitOK)
	}

	f.reset()
	r := run(t, f, opts{cfg: limited + "\nallow_global = true"}, "integration", "create", "cloudflare", "--label", "x", "--secret", "s")
	wantExit(t, r, ExitOK)
	r = run(t, f, opts{cfg: limited + "\nallow_global = true"}, "patch", "apply", "--patch", "3", "--server-ids", "12,99", "--confirm", "3")
	wantExit(t, r, ExitRefused)
	wantRequests(t, f, "POST /settings/externalapi")
}

// ---- hostile and awkward input ----

// Ids are restricted to a safe alphabet. A slash, even an encoded one, could
// make the server route a harmless-looking command to a different endpoint.
func TestHostilePathValuesAreRejected(t *testing.T) {
	f := newFake(t)
	for _, bad := range []string{
		"..", ".", "", "1 2", "1\n2", "1\t", "12/../99", "5/password", "5%2Fpassword", "5%2fpassword",
		"a?b=c", "a#b", "a;b", "a\\b", "%2e%2e", "12..34", "x/", "/x", "é",
	} {
		for _, args := range [][]string{
			{"server", "get", "--server", bad},
			{"webapp", "get", "--server", "12", "--webapp", bad},
			{"sysuser", "update", "--server", "12", "--user", bad, "--confirm", resourceUser},
		} {
			r := run(t, f, opts{cfg: unattendedCfg}, args...)
			if r.code != ExitUsage {
				t.Errorf("%q in %v: exit %d, want usage error", bad, args[:2], r.code)
			}
		}
	}
	wantRequests(t, f)

	for _, ok := range []string{"12", "0", "abc", "a-b_c", "daily", "v1.2", "a:b"} {
		f.reset()
		r := run(t, f, opts{}, "server", "get", "--server", ok)
		wantExit(t, r, ExitOK)
		wantRequests(t, f, "GET /servers/"+ok)
	}
}

// "_method" lets some frameworks treat a POST as a DELETE. It must never be sent.
func TestMethodOverrideIsRejected(t *testing.T) {
	f := newFake(t)
	for _, args := range [][]string{
		{"database", "grant", "add", "--server", "12", "--database", "5", "--body", `{"_method":"DELETE","id":9}`},
		{"database", "grant", "add", "--server", "12", "--database", "5", "--body", `{"_METHOD":"DELETE","id":9}`},
		{"firewall", "create", "--server", "12", "--body", `{"_method":"PUT"}`},
		{"api", "POST", "/servers/12/databases/5/grant", "--body", `{"_method":"DELETE"}`},
		{"api", "POST", "/servers/12/databases/5/grant", "--query", "_method=DELETE"},
		{"api", "GET", "/servers", "--query", "_Method=DELETE"},
	} {
		r := run(t, f, opts{cfg: unattendedCfg, tty: true, stdin: "yes\n"}, args...)
		if r.code != ExitUsage {
			t.Errorf("%v: exit %d, want usage error\n%s", args, r.code, r.stderr)
		}
	}
	wantRequests(t, f)
}

// Commands that run code on the server, grant access or overwrite a secret
// are destructive, whatever their HTTP method.
func TestPowerfulCommandsAreDestructive(t *testing.T) {
	f := newFake(t)
	for _, args := range [][]string{
		{"cron", "create", "--server", "12", "--username", "root", "--command", "id"},
		{"cron", "update", "--server", "12", "--cronjob", "3", "--command", "id"},
		{"supervisor", "create", "--server", "12", "--username", "root", "--command", "id"},
		{"sshkey", "add", "--server", "12", "--username", "root", "--public-key", "ssh-ed25519 AAAA"},
		{"sysuser", "create", "--server", "12", "--username", "x", "--sudoers"},
		{"sysuser", "update", "--server", "12", "--user", "5", "--sudoers"},
		{"sysuser", "update", "--server", "12", "--user", "5", "--body", `{"password":"x"}`},
		{"sysuser", "set-password", "--server", "12", "--user", "5", "--password", "x"},
		{"sysuser", "deploy-key", "--server", "12", "--user", "5"},
		{"dbuser", "set-password", "--server", "12", "--dbuser", "5", "--password", "x"},
		{"webapp", "git", "script", "--server", "12", "--webapp", "3", "--git", "4", "--deploy-script", "id"},
		{"webapp", "git", "deploy", "--server", "12", "--webapp", "3", "--git", "4"},
		{"atomic", "script", "add", "--project", "1", "--script", "id"},
		{"atomic", "script", "update", "--project", "1", "--script", "2"},
		{"atomic", "deploy", "--project", "1"},
		{"wordpress", "hub", "magic-link", "--server", "12", "--webapp", "3"},
		{"wordpress", "runcache", "magic-link", "--server", "12", "--webapp", "3"},
		{"wordpress", "staging", "push", "--server", "12", "--webapp", "3"},
		{"integration", "update", "cloudflare", "--integration", "9", "--secret", "x"},
		{"service", "action", "--server", "12", "--action", "stop", "--real-name", "nginx-rc"},
		{"firewall", "deploy", "--server", "12"},
		{"server", "ssh-config", "update", "--server", "12", "--prevent-root-login"},
		{"server", "change-ip", "start", "--server", "12", "--ip-address", "1.2.3.4"},
		{"server", "clean-disk", "--server", "12"},
		{"backup", "snapshot", "restore", "current", "--backup", "1", "--snapshot", "2"},
		{"patch", "apply", "--patch", "1", "--server-ids", "12"},
	} {
		r := run(t, f, opts{cfg: writeCfg, tty: true, stdin: "yes\n"}, args...)
		if r.code != ExitRefused {
			t.Errorf("%v: exit %d at max_risk=write, want refusal\n%s", args, r.code, r.stderr)
		}
	}
	wantRequests(t, f)
}

func TestUsageErrors(t *testing.T) {
	f := newFake(t)
	for _, args := range [][]string{
		{"nope"},
		{"server", "nope"},
		{"server", "get"},
		{"server", "get", "--server", "1", "extra"},
		{"server", "get", "--server", "1", "--bogus"},
		{"server", "list", "--output", "xml"},
		{"server", "list", "--per-page", "41"},
		{"server", "list", "--per-page", "-1"},
		{"server", "list", "--page", "-2"},
		{"server", "list", "--all", "--page", "2"},
		{"server", "get", "--server", "1", "--dry-run"},
		{"server", "get", "--server", "1", "--body", "{}"},
		{"database", "create", "--server", "1", "--name", "x", "--confirm", "x"},
		{"api", "GET"},
		{"api", "TRACE", "/servers"},
		{"api", "GET", "servers"},
		{"api", "GET", "/servers/../settings"},
		{"api", "GET", "/servers?page=2"},
		{"api", "GET", "https://evil.test/servers"},
		{"api", "GET", "//evil.test/servers"},
		{"api", "GET", "/"},
		{"api", "GET", "/servers//99"},
		{"api", "GET", "/servers/%2F99"},
		{"api", "GET", "/servers/%39%39"},
		{"api", "GET", "/servers;/99"},
		{"api", "GET", "/servers/99/"},
		{"api", "GET", "/servers/a b"},
		{"api", "GET", "/servers/..%2Fsettings"},
		{"api", "GET", "/servers", "--query", "novalue"},
		{"api", "GET", "/servers", "--body", "{}"},
	} {
		r := run(t, f, opts{cfg: writeCfg}, args...)
		if r.code != ExitUsage {
			t.Errorf("%v: exit %d, want %d\n%s", args, r.code, ExitUsage, r.stderr)
			continue
		}
		if r.errBody(t)["kind"] != "usage" {
			t.Errorf("%v: %s", args, r.stderr)
		}
	}
	wantRequests(t, f)
}

func TestGroupsPrintHelp(t *testing.T) {
	f := newFake(t)
	for _, args := range [][]string{{}, {"server"}, {"webapp", "git"}, {"--help"}, {"server", "delete", "--help"}, {"--version"}} {
		r := run(t, f, opts{}, args...)
		wantExit(t, r, ExitOK)
		if r.stdout == "" {
			t.Errorf("%v printed nothing", args)
		}
	}
	wantRequests(t, f)
}

// ---- pagination ----

func TestPaginationFlags(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{}, "webapp", "list", "--server", "12", "--page", "2", "--per-page", "10", "--search", "shop", "--sort-column", "name")
	wantExit(t, r, ExitOK)
	q, _ := url.ParseQuery(f.requests()[0].Query)
	if q.Get("page") != "2" || q.Get("perPage") != "10" || q.Get("search") != "shop" || q.Get("sortColumn") != "name" {
		t.Errorf("query: %v", q)
	}

	// The patch detail endpoint documents per_page, not perPage.
	f.reset()
	r = run(t, f, opts{}, "patch", "get", "--patch", "3", "--per-page", "5")
	wantExit(t, r, ExitOK)
	if q, _ := url.ParseQuery(f.requests()[0].Query); q.Get("per_page") != "5" {
		t.Errorf("query: %v", q)
	}
}

func TestAllWalksEveryPage(t *testing.T) {
	f := newFake(t)
	f.handler = func(w http.ResponseWriter, r *http.Request) bool {
		page := r.URL.Query().Get("page")
		fmt.Fprintf(w, `{"data":[{"id":"p%s"}],"meta":{"pagination":{"current_page":%s,"total_pages":3}}}`, page, page)
		return true
	}
	r := run(t, f, opts{}, "server", "list", "--all")
	wantExit(t, r, ExitOK)
	if len(f.requests()) != 3 {
		t.Fatalf("%d requests, want 3", len(f.requests()))
	}
	data := r.json(t)["data"].([]any)
	if len(data) != 3 || data[2].(map[string]any)["id"] != "p3" {
		t.Errorf("merged: %s", r.stdout)
	}
	if q, _ := url.ParseQuery(f.requests()[0].Query); q.Get("perPage") != "40" {
		t.Errorf("--all should ask for the largest page: %v", q)
	}
}

func TestAllWithoutPaginationBlockStops(t *testing.T) {
	f := newFake(t)
	f.handler = func(w http.ResponseWriter, _ *http.Request) bool { fmt.Fprint(w, `{"data":[{"id":1}]}`); return true }
	r := run(t, f, opts{}, "server", "list", "--all")
	wantExit(t, r, ExitOK)
	if len(f.requests()) != 1 {
		t.Fatalf("%d requests, want 1", len(f.requests()))
	}
}

// ---- API failures ----

func TestAPIErrorsMapToExitCodes(t *testing.T) {
	cases := []struct {
		status, exit int
		kind         string
	}{
		{401, ExitAuth, "auth"}, {403, ExitAuth, "auth"}, {404, ExitNotFound, "not_found"},
		{422, ExitValidation, "validation"}, {429, ExitRateLimit, "rate_limited"},
		{500, ExitServer, "server_error"}, {503, ExitServer, "server_error"}, {418, ExitInternal, "http_error"},
	}
	for _, c := range cases {
		f := newFake(t)
		f.handler = func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(c.status)
			fmt.Fprint(w, `{"message":"The given data was invalid.","errors":{"name":["The name has already been taken."]}}`)
			return true
		}
		r := run(t, f, opts{cfg: writeCfg}, "database", "create", "--server", "1", "--name", "x")
		wantExit(t, r, c.exit)
		e := r.errBody(t)
		if e["kind"] != c.kind || e["status"] != float64(c.status) || e["message"] != "The given data was invalid." {
			t.Errorf("%d: %v", c.status, e)
		}
		if e["details"].(map[string]any)["errors"] == nil {
			t.Errorf("%d: validation details lost: %v", c.status, e)
		}
		if r.stdout != "" {
			t.Errorf("%d: stdout should be empty on failure: %s", c.status, r.stdout)
		}
		if c.status == 429 && len(f.requests()) != 4 {
			t.Errorf("429 should be retried 3 times, saw %d requests", len(f.requests()))
		}
	}
}

func TestNonJSONReplies(t *testing.T) {
	f := newFake(t)
	f.handler = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/servers/1/installationscript":
			fmt.Fprint(w, "#!/bin/bash\necho hi\n")
		case "/servers/1/stats":
			w.WriteHeader(204)
		case "/servers/1/hardwareinfo":
			w.WriteHeader(502)
			fmt.Fprint(w, "<html><h1>Bad Gateway</h1></html>")
		default:
			return false
		}
		return true
	}
	r := run(t, f, opts{}, "server", "install-script", "--server", "1")
	wantExit(t, r, ExitOK)
	if r.stdout != "#!/bin/bash\necho hi\n" {
		t.Errorf("plain text should pass through: %q", r.stdout)
	}
	r = run(t, f, opts{}, "server", "stats", "--server", "1")
	wantExit(t, r, ExitOK)
	if m := r.json(t); m["ok"] != true || m["status"] != float64(204) {
		t.Errorf("empty reply: %s", r.stdout)
	}
	r = run(t, f, opts{}, "server", "hardware", "--server", "1")
	wantExit(t, r, ExitServer)
	if !strings.Contains(fmt.Sprint(r.errBody(t)["details"]), "Bad Gateway") {
		t.Errorf("html error: %s", r.stderr)
	}
	r = run(t, f, opts{}, "server", "install-script", "--server", "1", "--output", "table")
	wantExit(t, r, ExitOK)
}

func TestNetworkFailure(t *testing.T) {
	f := newFake(t)
	f.srv.CloseClientConnections()
	f.srv.Close()
	r := run(t, f, opts{}, "server", "list")
	wantExit(t, r, ExitNetwork)
	if r.errBody(t)["kind"] != "network" {
		t.Errorf("stderr: %s", r.stderr)
	}
}

// ---- built-in commands ----

func TestPing(t *testing.T) {
	f := newFake(t)
	f.handler = func(w http.ResponseWriter, _ *http.Request) bool { fmt.Fprint(w, `{"message":"pong"}`); return true }
	r := run(t, f, opts{}, "ping")
	wantExit(t, r, ExitOK)
	wantRequests(t, f, "GET /ping")
	if r.json(t)["message"] != "pong" {
		t.Errorf("stdout: %s", r.stdout)
	}
}

func TestCommandsListing(t *testing.T) {
	f := newFake(t)
	ops, _ := catalog.Load()

	r := run(t, f, opts{cfg: writeCfg}, "commands")
	wantExit(t, r, ExitOK)
	m := r.json(t)
	list := m["commands"].([]any)
	if len(list) != len(ops) || m["maxRisk"] != "write" {
		t.Fatalf("%d commands listed, catalog has %d; maxRisk %v", len(list), len(ops), m["maxRisk"])
	}
	for _, item := range list {
		c := item.(map[string]any)
		want := c["risk"] != "destructive"
		if c["allowed"] != want {
			t.Errorf("%s: allowed=%v under max_risk write", c["command"], c["allowed"])
		}
		if c["risk"] == "destructive" && c["confirm"] == nil {
			t.Errorf("%s: destructive command does not say what to confirm", c["command"])
		}
	}

	r = run(t, f, opts{}, "commands", "webapp", "git")
	wantExit(t, r, ExitOK)
	sub := r.json(t)["commands"].([]any)
	if len(sub) != 6 {
		t.Errorf("webapp git has %d commands, want 6", len(sub))
	}
	deploy := map[string]any{}
	for _, item := range sub {
		if c := item.(map[string]any); c["command"] == "webapp git deploy" {
			deploy = c
		}
	}
	if deploy["risk"] != "destructive" || deploy["allowed"] != false || deploy["method"] != "PUT" || len(deploy["flags"].([]any)) != 3 {
		t.Errorf("webapp git deploy: %v", deploy)
	}

	r = run(t, f, opts{}, "commands", "--risk", "destructive", "--output", "table")
	wantExit(t, r, ExitOK)
	if !strings.Contains(r.stdout, "server delete") || strings.Contains(r.stdout, "server list") {
		t.Errorf("table: %s", r.stdout)
	}
	r = run(t, f, opts{}, "commands", "--risk", "nope")
	wantExit(t, r, ExitUsage)
	wantRequests(t, f)
}

func TestConfigShow(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{cfg: "max_risk = \"write\"\nservers = [12, 34]\ntoken_command = \"echo " + testToken + "\""}, "config", "show", "--max-risk", "read")
	wantExit(t, r, ExitOK)
	m := r.json(t)
	if m["maxRisk"] != "read" || fmt.Sprint(m["servers"]) != "[12 34]" || m["destructivePrompt"] != true ||
		m["token"] != "from environment variable RUNCLOUD_TOKEN" || m["baseUrl"] != f.srv.URL {
		t.Errorf("config show: %s", r.stdout)
	}
	r = run(t, f, opts{noTok: true}, "config", "show")
	if r.json(t)["token"] != "missing" {
		t.Errorf("config show without a token: %s", r.stdout)
	}
	wantRequests(t, f)
}

func TestTokenFromCommand(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{noTok: true, cfg: `token_command = "printf '` + testToken + `'"`}, "server", "list")
	wantExit(t, r, ExitOK)
	if f.requests()[0].Auth != "Bearer "+testToken {
		t.Errorf("auth: %q", f.requests()[0].Auth)
	}
}

func TestRawAPICommand(t *testing.T) {
	f := newFake(t)
	r := run(t, f, opts{}, "api", "get", "/servers", "--query", "page=2", "--query", "search=a b")
	wantExit(t, r, ExitOK)
	wantRequests(t, f, "GET /servers")
	if q, _ := url.ParseQuery(f.requests()[0].Query); q.Get("page") != "2" || q.Get("search") != "a b" {
		t.Errorf("query: %v", q)
	}

	// Every non-GET is destructive: refused below that ceiling.
	f.reset()
	for _, cfg := range []string{"", writeCfg} {
		for _, method := range []string{"POST", "PATCH", "PUT", "DELETE"} {
			r = run(t, f, opts{cfg: cfg, tty: true, stdin: "yes\n"}, "api", method, "/servers/1/x", "--body", `{"a":1}`)
			wantExit(t, r, ExitRefused)
		}
	}
	// Even with the prompt switched off in the config, a raw change needs a person.
	r = run(t, f, opts{cfg: unattendedCfg}, "api", "DELETE", "/servers/1")
	wantExit(t, r, ExitRefused)
	if r.errBody(t)["details"].(map[string]any)["reason"] != "prompt" {
		t.Errorf("stderr: %s", r.stderr)
	}
	r = run(t, f, opts{cfg: unattendedCfg, tty: true, stdin: "no\n"}, "api", "DELETE", "/servers/1")
	wantExit(t, r, ExitRefused)
	wantRequests(t, f)

	r = run(t, f, opts{cfg: unattendedCfg, tty: true, stdin: "yes\n"}, "api", "post", "/servers/1/x", "--body", `{"a":1}`)
	wantExit(t, r, ExitOK)
	wantRequests(t, f, "POST /servers/1/x")
	if f.requests()[0].Body != `{"a":1}` {
		t.Errorf("body: %s", f.requests()[0].Body)
	}

	f.reset()
	r = run(t, f, opts{cfg: unattendedCfg}, "api", "DELETE", "/servers/1", "--dry-run")
	wantExit(t, r, ExitOK)
	if r.json(t)["needsInteractiveApproval"] != true {
		t.Errorf("dry run: %s", r.stdout)
	}
	wantRequests(t, f)
}

func TestTableOutput(t *testing.T) {
	f := newFake(t)
	f.handler = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/servers" {
			fmt.Fprint(w, `{"data":[{"id":1,"name":"alpha","ipAddress":"1.1.1.1","meta":{"x":1}},{"id":2,"name":"beta\tx","ipAddress":null}],"meta":{}}`)
			return true
		}
		return false
	}
	r := run(t, f, opts{}, "server", "list", "--output", "table")
	wantExit(t, r, ExitOK)
	lines := strings.Split(strings.TrimSpace(r.stdout), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "ID") || !strings.Contains(lines[0], "NAME") || !strings.Contains(lines[0], "IPADDRESS") ||
		strings.Contains(lines[0], "META") || !strings.Contains(lines[1], "alpha") || !strings.Contains(lines[2], "beta x") {
		t.Errorf("table:\n%s", r.stdout)
	}
	r = run(t, f, opts{}, "server", "get", "--server", "1", "--output", "table")
	wantExit(t, r, ExitOK)
	if !strings.Contains(r.stdout, "FIELD") || !strings.Contains(r.stdout, resourceName) {
		t.Errorf("object table:\n%s", r.stdout)
	}
}

// ---- every command in the catalog ----

func argsFor(op catalog.Operation) (args []string, values map[string]string) {
	args = append(args, op.Command...)
	values = map[string]string{}
	for i, p := range op.PathParams {
		v := fmt.Sprint(100 + i)
		values[p] = v
		args = append(args, "--"+p, v)
	}
	return args, values
}

func expectedPath(op catalog.Operation, values map[string]string) string {
	p := op.Path
	for k, v := range values {
		p = strings.ReplaceAll(p, "{"+k+"}", v)
	}
	return p
}

// With no config, every read command reaches the API with the documented
// method and path, and every other command is refused before any request.
func TestEveryCommandUnderReadOnly(t *testing.T) {
	ops, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) < 230 {
		t.Fatalf("catalog has only %d operations", len(ops))
	}
	f := newFake(t)
	for _, op := range ops {
		f.reset()
		args, values := argsFor(op)
		if op.Confirm != nil {
			args = append(args, "--confirm", rightConfirm(op, values))
		}
		r := run(t, f, opts{tty: true, stdin: "yes\n"}, args...)
		if op.Risk == catalog.Read {
			if r.code != ExitOK {
				t.Errorf("%s: exit %d: %s", op.Name(), r.code, r.stderr)
				continue
			}
			reqs := f.requests()
			if len(reqs) != 1 || reqs[0].Method != "GET" || reqs[0].Path != expectedPath(op, values) {
				t.Errorf("%s: requests %+v, want GET %s", op.Name(), reqs, expectedPath(op, values))
			}
			continue
		}
		if r.code != ExitRefused {
			t.Errorf("%s (%s): exit %d, want refusal", op.Name(), op.Risk, r.code)
		}
		if n := len(f.requests()); n != 0 {
			t.Errorf("%s (%s): %d request(s) reached the API under a read-only policy", op.Name(), op.Risk, n)
		}
	}
}

// At the write ceiling, write commands go through and destructive ones do not.
func TestEveryCommandUnderWrite(t *testing.T) {
	ops, _ := catalog.Load()
	f := newFake(t)
	for _, op := range ops {
		if op.Risk == catalog.Read {
			continue
		}
		f.reset()
		args, values := argsFor(op)
		if op.Confirm != nil {
			args = append(args, "--confirm", rightConfirm(op, values))
		}
		r := run(t, f, opts{cfg: writeCfg, tty: true, stdin: "yes\n"}, args...)
		reqs := f.requests()
		if op.Risk == catalog.Destructive {
			if r.code != ExitRefused || len(reqs) != 0 {
				t.Errorf("%s: destructive command not refused at write (exit %d, %d requests)", op.Name(), r.code, len(reqs))
			}
			continue
		}
		if r.code != ExitOK || len(reqs) != 1 || reqs[0].Method != op.Method || reqs[0].Path != expectedPath(op, values) {
			t.Errorf("%s: exit %d, requests %+v, want %s %s\n%s", op.Name(), r.code, reqs, op.Method, expectedPath(op, values), r.stderr)
			continue
		}
		var body map[string]any
		if reqs[0].Body != "" {
			if err := json.Unmarshal([]byte(reqs[0].Body), &body); err != nil {
				t.Errorf("%s: body is not JSON: %s", op.Name(), reqs[0].Body)
			}
		}
		for k, v := range op.FixedBody {
			if fmt.Sprint(body[k]) != fmt.Sprint(v) {
				t.Errorf("%s: body[%s] = %v, want fixed value %v", op.Name(), k, body[k], v)
			}
		}
	}
}

// Every destructive command passes each gate in turn: no confirm, wrong
// confirm, no terminal, a "no", and finally a "yes".
func TestEveryDestructiveCommandGates(t *testing.T) {
	ops, _ := catalog.Load()
	f := newFake(t)
	count := 0
	for _, op := range ops {
		if op.Risk != catalog.Destructive {
			continue
		}
		count++
		base, values := argsFor(op)
		right := rightConfirm(op, values)
		if right == "" {
			t.Errorf("%s: no confirm value known for field %q", op.Name(), op.Confirm.Field)
			continue
		}
		// The other identifying fields of the same resource must not be accepted.
		for _, other := range []string{resourceName, resourceLabel, resourceUser} {
			if other == right || op.Confirm.Param != "" {
				continue
			}
			f.reset()
			r := run(t, f, opts{cfg: unattendedCfg}, append(append([]string{}, base...), "--confirm", other)...)
			if r.code != ExitRefused {
				t.Errorf("%s: accepted %q, which is not its %s", op.Name(), other, op.Confirm.Field)
			}
		}
		changed := func() bool {
			for _, r := range f.requests() {
				if r.Method != "GET" {
					return true
				}
			}
			return false
		}
		steps := []struct {
			name    string
			o       opts
			confirm string
			ok      bool
		}{
			{"no confirm", opts{cfg: unattendedCfg, tty: true, stdin: "yes\n"}, "", false},
			{"wrong confirm", opts{cfg: unattendedCfg, tty: true, stdin: "yes\n"}, "something-else", false},
			{"no terminal", opts{cfg: destructiveCfg, stdin: "yes\n"}, right, false},
			{"declined", opts{cfg: destructiveCfg, tty: true, stdin: "no\n"}, right, false},
			{"approved", opts{cfg: destructiveCfg, tty: true, stdin: "yes\n"}, right, true},
			{"unattended", opts{cfg: unattendedCfg}, right, true},
		}
		for _, s := range steps {
			f.reset()
			args := base
			if s.confirm != "" {
				args = append(append([]string{}, base...), "--confirm", s.confirm)
			}
			r := run(t, f, s.o, args...)
			if s.ok {
				reqs := f.requests()
				last := recorded{}
				if len(reqs) > 0 {
					last = reqs[len(reqs)-1]
				}
				if r.code != ExitOK || last.Method != op.Method || last.Path != expectedPath(op, values) {
					t.Errorf("%s / %s: exit %d, last request %s %s, want %s %s\n%s",
						op.Name(), s.name, r.code, last.Method, last.Path, op.Method, expectedPath(op, values), r.stderr)
				}
				if op.Confirm.Lookup != "" && (len(reqs) != 2 || reqs[0].Method != "GET" || reqs[0].Path != expectedPath(catalog.Operation{Path: op.Confirm.Lookup}, values)) {
					t.Errorf("%s / %s: confirm lookup missing or wrong: %+v", op.Name(), s.name, reqs)
				}
				continue
			}
			if r.code != ExitRefused {
				t.Errorf("%s / %s: exit %d, want refusal\n%s", op.Name(), s.name, r.code, r.stderr)
			}
			if changed() {
				t.Errorf("%s / %s: a change reached the API", op.Name(), s.name)
			}
		}
	}
	if count < 60 {
		t.Errorf("only %d destructive commands exercised", count)
	}
}

// Every path flag of every command rejects ids that could alter the route.
func TestEveryCommandRejectsHostileIDs(t *testing.T) {
	ops, _ := catalog.Load()
	f := newFake(t)
	checked := 0
	for _, op := range ops {
		for i := range op.PathParams {
			for _, bad := range []string{"x/../y", "5%2Fpassword", "5/password"} {
				args := append([]string{}, op.Command...)
				values := map[string]string{}
				for j, p := range op.PathParams {
					v := fmt.Sprint(100 + j)
					if i == j {
						v = bad
					}
					values[p] = v
					args = append(args, "--"+p, v)
				}
				if op.Confirm != nil {
					args = append(args, "--confirm", rightConfirm(op, values))
				}
				r := run(t, f, opts{cfg: unattendedCfg}, args...)
				checked++
				if r.code != ExitUsage {
					t.Errorf("%s --%s %q: exit %d, want usage error", op.Name(), op.PathParams[i], bad, r.code)
				}
			}
		}
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("%d request(s) reached the API with a hostile id", n)
	}
	if checked < 900 {
		t.Errorf("only %d cases checked", checked)
	}
}
