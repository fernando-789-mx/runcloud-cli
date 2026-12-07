// Package policy decides whether a command may run.
package policy

import (
	"fmt"
	"slices"
	"strings"

	"github.com/fernando-789-mx/runcloud-cli/internal/catalog"
	"github.com/fernando-789-mx/runcloud-cli/internal/config"
)

// Request describes one command about to run.
type Request struct {
	Op          catalog.Operation
	Server      string   // server id named in the path, "" when the path names none
	BodyServers []string // server ids named in the request body
	Cfg         config.Config
	FlagMaxRisk catalog.Risk // from --max-risk, "" when absent
	Raw         bool         // the "api" escape hatch
}

// Refusal explains why a command was not allowed.
type Refusal struct {
	Reason  string // risk, server, global, confirm, prompt
	Message string
}

func (r *Refusal) Error() string { return r.Message }

// Effective is the risk ceiling in force: the config's, lowered by --max-risk
// when that is lower. --max-risk can never raise it.
func Effective(cfg config.Config, flag catalog.Risk) catalog.Risk {
	if flag != "" && flag.Level() < cfg.MaxRisk.Level() {
		return flag
	}
	return cfg.MaxRisk
}

// Check applies the risk ceiling and the server allowlist. It returns nil when
// the command may proceed to the confirm and prompt gates.
func Check(req Request) *Refusal {
	limit := Effective(req.Cfg, req.FlagMaxRisk)
	if req.Op.Risk.Level() > limit.Level() {
		return &Refusal{Reason: "risk", Message: fmt.Sprintf(
			"%q is a %s command and this machine is limited to %s. "+
				"Only a person can change that, by setting max_risk in %s. "+
				"No flag or environment variable raises it. Report this to the user instead of looking for another way.",
			req.Op.Name(), req.Op.Risk, limit, req.Cfg.Path)}
	}
	if len(req.Cfg.Servers) == 0 {
		return nil
	}
	allowed := strings.Join(req.Cfg.Servers, ", ")
	for _, id := range append([]string{req.Server}, req.BodyServers...) {
		if id != "" && !slices.Contains(req.Cfg.Servers, id) {
			return &Refusal{Reason: "server", Message: fmt.Sprintf(
				"server %s is not in the allowed list (%s) set in %s.", id, allowed, req.Cfg.Path)}
		}
	}
	if req.Server == "" && req.Op.Risk != catalog.Read && !req.Cfg.AllowGlobal {
		return &Refusal{Reason: "global", Message: fmt.Sprintf(
			"%q changes an account-wide resource, and this machine is limited to servers %s. "+
				"A person can permit it with allow_global = true in %s.",
			req.Op.Name(), allowed, req.Cfg.Path)}
	}
	return nil
}

// NeedsConfirm reports whether --confirm must be given and checked.
func NeedsConfirm(op catalog.Operation) bool {
	return op.Risk == catalog.Destructive && op.Confirm != nil
}

// NeedsPrompt reports whether a person at a terminal must approve the command.
// Raw non-read calls always need it: the CLI cannot tell what they do.
func NeedsPrompt(req Request) bool {
	if req.Op.Risk != catalog.Destructive {
		return false
	}
	return req.Raw || req.Cfg.DestructivePrompt
}
