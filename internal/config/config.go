// Package config loads the one file where a human sets what the CLI may do.
//
// The permission level deliberately has no flag and no environment variable:
// an agent can add either to its own command line.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"

	"github.com/fernando-789-mx/runcloud-cli/internal/catalog"
)

// DefaultBaseURL is the RunCloud API v3 endpoint.
const DefaultBaseURL = "https://manage.runcloud.io/api/v3"

// TokenEnv is the environment variable that carries the API token.
const TokenEnv = "RUNCLOUD_TOKEN"

// Config is the effective policy and connection settings.
type Config struct {
	Path              string       // file it was read from
	Exists            bool         // false when the file is absent and defaults apply
	MaxRisk           catalog.Risk // highest risk level allowed
	Servers           []string     // if non-empty, the only server ids that may be touched
	AllowGlobal       bool         // under an allowlist, permit changes to account-wide resources
	DestructivePrompt bool         // require an interactive confirmation for destructive commands
	TokenCommand      string       // shell command that prints the token
	BaseURL           string
}

type file struct {
	MaxRisk           *string `toml:"max_risk"`
	Servers           []any   `toml:"servers"`
	AllowGlobal       bool    `toml:"allow_global"`
	DestructivePrompt *bool   `toml:"destructive_prompt"`
	TokenCommand      string  `toml:"token_command"`
	BaseURL           string  `toml:"base_url"`
}

// DefaultPath is <home>/.config/runcloud/config.toml, with the home directory
// taken from the operating system's user database. $HOME and XDG_CONFIG_HOME
// are ignored on purpose: whoever controls the environment would otherwise
// control which policy file is read.
func DefaultPath() (string, error) {
	home, err := userDBHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "runcloud", "config.toml"), nil
}

var (
	homeOnce sync.Once
	homeDir  string
	homeErr  error
)

// userDBHome returns the current user's home directory as recorded by the
// system, never as claimed by the environment.
//
// The standard library is not enough on its own: in builds without cgo (and
// with the osusergo tag) user.Current and user.LookupId quietly fall back to
// $HOME when the user is missing from /etc/passwd. So /etc/passwd is read
// directly first, and the library is consulted only with the environment
// variables it could fall back to removed. A fallback then yields an empty
// home, which is rejected, and the caller stays read-only.
func userDBHome() (string, error) {
	homeOnce.Do(func() {
		if runtime.GOOS != "windows" {
			if h, ok := passwdHome("/etc/passwd", strconv.Itoa(os.Getuid())); ok {
				homeDir = h
				return
			}
			for _, k := range []string{"HOME", "USER", "LOGNAME"} {
				if v, set := os.LookupEnv(k); set {
					os.Unsetenv(k)
					defer os.Setenv(k, v)
				}
			}
		}
		u, err := user.Current()
		switch {
		case err != nil:
			homeErr = fmt.Errorf("the current user is not in the system user database: %w", err)
		case u.HomeDir == "" || !filepath.IsAbs(u.HomeDir):
			homeErr = errors.New("the current user has no home directory in the system user database")
		default:
			homeDir = u.HomeDir
		}
	})
	return homeDir, homeErr
}

// passwdHome finds the home directory of a numeric uid in a passwd file.
func passwdHome(file, uid string) (string, bool) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, ":")
		if len(f) >= 6 && f[2] == uid && filepath.IsAbs(f[5]) {
			return f[5], true
		}
	}
	return "", false
}

// Defaults is the policy when no config file exists: read-only.
func Defaults(path string) Config {
	return Config{Path: path, MaxRisk: catalog.Read, DestructivePrompt: true, BaseURL: DefaultBaseURL}
}

// Load reads the config file. A missing file yields read-only defaults. Any
// problem in an existing file is an error: the CLI refuses to run rather than
// guess at a policy.
func Load(path string) (Config, error) {
	cfg := Defaults(path)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("config %s: %w", path, err)
	}
	cfg.Exists = true

	var f file
	md, err := toml.Decode(string(data), &f)
	if err != nil {
		return cfg, fmt.Errorf("config %s: %w", path, err)
	}
	if extra := md.Undecoded(); len(extra) > 0 {
		keys := make([]string, len(extra))
		for i, k := range extra {
			keys[i] = k.String()
		}
		return cfg, fmt.Errorf("config %s: unknown key(s): %s", path, strings.Join(keys, ", "))
	}
	if f.MaxRisk != nil {
		r, err := catalog.ParseRisk(*f.MaxRisk)
		if err != nil {
			return cfg, fmt.Errorf("config %s: max_risk: %w", path, err)
		}
		cfg.MaxRisk = r
	}
	for _, s := range f.Servers {
		switch v := s.(type) {
		case int64:
			cfg.Servers = append(cfg.Servers, fmt.Sprint(v))
		case string:
			if strings.TrimSpace(v) == "" {
				return cfg, fmt.Errorf("config %s: servers: empty id", path)
			}
			cfg.Servers = append(cfg.Servers, strings.TrimSpace(v))
		default:
			return cfg, fmt.Errorf("config %s: servers: ids must be numbers or strings", path)
		}
	}
	if f.Servers != nil && len(cfg.Servers) == 0 {
		return cfg, fmt.Errorf("config %s: servers is an empty list; remove the key to allow every server", path)
	}
	cfg.AllowGlobal = f.AllowGlobal
	if f.DestructivePrompt != nil {
		cfg.DestructivePrompt = *f.DestructivePrompt
	}
	cfg.TokenCommand = strings.TrimSpace(f.TokenCommand)
	if f.BaseURL != "" {
		u, err := url.Parse(f.BaseURL)
		local := err == nil && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
			!(u.Scheme == "https" || (u.Scheme == "http" && local)) {
			return cfg, fmt.Errorf("config %s: base_url must be an https URL with no credentials or query", path)
		}
		cfg.BaseURL = strings.TrimRight(f.BaseURL, "/")
	}
	return cfg, nil
}

// TokenSource says where the token would come from, without reading it.
func (c Config) TokenSource(getenv func(string) string) string {
	switch {
	case getenv(TokenEnv) != "":
		return "environment variable " + TokenEnv
	case c.TokenCommand != "":
		return "token_command in " + c.Path
	}
	return ""
}

// Token returns the API token from RUNCLOUD_TOKEN or, failing that, from the
// config's token_command.
func (c Config) Token(getenv func(string) string) (string, error) {
	if t := strings.TrimSpace(getenv(TokenEnv)); t != "" {
		return t, nil
	}
	if c.TokenCommand == "" {
		return "", fmt.Errorf("no API token: set %s, or set token_command in %s", TokenEnv, c.Path)
	}
	out, err := exec.Command("/bin/sh", "-c", c.TokenCommand).Output()
	if err != nil {
		return "", fmt.Errorf("token_command failed: %w", err)
	}
	t := strings.TrimSpace(string(out))
	if t == "" {
		return "", errors.New("token_command printed nothing")
	}
	return t, nil
}
