package policy

import (
	"testing"

	"github.com/fernando-789-mx/runcloud-cli/internal/catalog"
	"github.com/fernando-789-mx/runcloud-cli/internal/config"
)

var risks = []catalog.Risk{catalog.Read, catalog.Write, catalog.Destructive}

func op(r catalog.Risk) catalog.Operation {
	o := catalog.Operation{ID: "t", Command: []string{"x"}, Risk: r, Method: "POST", Path: "/x"}
	if r == catalog.Destructive {
		o.Confirm = &catalog.Confirm{Param: "x"}
	}
	return o
}

func cfg(max catalog.Risk) config.Config {
	c := config.Defaults("/home/u/.config/runcloud/config.toml")
	c.MaxRisk = max
	return c
}

// Every pairing of command risk and configured ceiling.
func TestRiskCeiling(t *testing.T) {
	for _, max := range risks {
		for _, r := range risks {
			got := Check(Request{Op: op(r), Cfg: cfg(max)})
			wantAllowed := r.Level() <= max.Level()
			if (got == nil) != wantAllowed {
				t.Errorf("risk %s under max %s: allowed=%v, want %v", r, max, got == nil, wantAllowed)
			}
			if got != nil && got.Reason != "risk" {
				t.Errorf("reason = %q", got.Reason)
			}
		}
	}
}

// --max-risk lowers the ceiling and never raises it, for every pairing.
func TestFlagOnlyLowers(t *testing.T) {
	for _, max := range risks {
		for _, flag := range risks {
			eff := Effective(cfg(max), flag)
			want := max
			if flag.Level() < max.Level() {
				want = flag
			}
			if eff != want {
				t.Errorf("config %s, flag %s: effective %s, want %s", max, flag, eff, want)
			}
			if eff.Level() > max.Level() {
				t.Errorf("flag %s raised the ceiling above %s", flag, max)
			}
		}
		if Effective(cfg(max), "") != max {
			t.Errorf("no flag must leave %s unchanged", max)
		}
	}
	if Check(Request{Op: op(catalog.Write), Cfg: cfg(catalog.Read), FlagMaxRisk: catalog.Destructive}) == nil {
		t.Error("--max-risk destructive must not unlock a write under a read config")
	}
	if Check(Request{Op: op(catalog.Write), Cfg: cfg(catalog.Destructive), FlagMaxRisk: catalog.Read}) == nil {
		t.Error("--max-risk read must block a write under a destructive config")
	}
}

func TestUnknownRiskIsNeverAllowed(t *testing.T) {
	if Check(Request{Op: op("bogus"), Cfg: cfg(catalog.Destructive)}) == nil {
		t.Error("an operation with an unknown risk must be refused")
	}
}

func TestServerAllowlist(t *testing.T) {
	limited := cfg(catalog.Destructive)
	limited.Servers = []string{"12", "34"}
	global := limited
	global.AllowGlobal = true

	cases := []struct {
		name   string
		cfg    config.Config
		risk   catalog.Risk
		server string
		body   []string
		reason string // "" means allowed
	}{
		{"listed server", limited, catalog.Destructive, "12", nil, ""},
		{"second listed server", limited, catalog.Write, "34", nil, ""},
		{"unlisted server, read", limited, catalog.Read, "99", nil, "server"},
		{"unlisted server, write", limited, catalog.Write, "99", nil, "server"},
		{"id that only shares a prefix", limited, catalog.Read, "1", nil, "server"},
		{"account-wide read", limited, catalog.Read, "", nil, ""},
		{"account-wide write", limited, catalog.Write, "", nil, "global"},
		{"account-wide destructive", limited, catalog.Destructive, "", nil, "global"},
		{"account-wide write with allow_global", global, catalog.Write, "", nil, ""},
		{"listed server, body names unlisted", limited, catalog.Write, "12", []string{"99"}, "server"},
		{"listed server, body names listed", limited, catalog.Write, "12", []string{"34"}, ""},
		{"allow_global, body names unlisted", global, catalog.Write, "", []string{"34", "99"}, "server"},
		{"no allowlist, any server", cfg(catalog.Write), catalog.Write, "99", []string{"77"}, ""},
		{"no allowlist, account-wide write", cfg(catalog.Write), catalog.Write, "", nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Check(Request{Op: op(c.risk), Server: c.server, BodyServers: c.body, Cfg: c.cfg})
			switch {
			case c.reason == "" && got != nil:
				t.Errorf("refused: %s", got.Message)
			case c.reason != "" && got == nil:
				t.Errorf("allowed, want refusal %q", c.reason)
			case c.reason != "" && got.Reason != c.reason:
				t.Errorf("reason %q, want %q", got.Reason, c.reason)
			}
		})
	}
}

func TestConfirmAndPrompt(t *testing.T) {
	withPrompt, noPrompt := cfg(catalog.Destructive), cfg(catalog.Destructive)
	noPrompt.DestructivePrompt = false

	for _, r := range risks {
		wantConfirm := r == catalog.Destructive
		if NeedsConfirm(op(r)) != wantConfirm {
			t.Errorf("NeedsConfirm(%s) != %v", r, wantConfirm)
		}
		if got := NeedsPrompt(Request{Op: op(r), Cfg: withPrompt}); got != wantConfirm {
			t.Errorf("NeedsPrompt(%s, prompt on) = %v", r, got)
		}
		if NeedsPrompt(Request{Op: op(r), Cfg: noPrompt}) {
			t.Errorf("NeedsPrompt(%s, prompt off) must be false", r)
		}
	}
	// Raw non-read calls need a person even when the prompt is switched off.
	if !NeedsPrompt(Request{Op: op(catalog.Destructive), Cfg: noPrompt, Raw: true}) {
		t.Error("raw destructive call must always prompt")
	}
	if NeedsPrompt(Request{Op: op(catalog.Read), Cfg: withPrompt, Raw: true}) {
		t.Error("raw read must not prompt")
	}
}
