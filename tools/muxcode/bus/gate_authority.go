package bus

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// A wait_human gate is the only control standing between a graph run and an
// irreversible, externally visible action — a pushed branch, an opened PR.
// MUX-144: it was openable by every role holding the `Bash(muxcode *)` glob,
// which is every role, so an autonomous run could raise a gate and release it
// itself. Observed live 2026-09-03: a gate went from pending to done in four
// seconds on a run nobody requested, and the commit dispatch behind it was
// stopped by the commit agent's own judgement rather than by any control.
//
// The check lives here rather than in cmd/graph.go because two roads reach the
// release — `muxcode graph approve` and the graph TUI — and a control verified
// on one road is not verified on all of them (MUX-142). ApproveGraphGate is
// where they meet.

// gateApprovalAuthorityDefault is who may release a gate: a person, and no
// agent. The narrow default is deliberate — a stalled autonomous arc is
// recoverable and a pushed branch is not — and it matches the humanness rule
// unverifiedHoldReleased already enforces on these same markers.
var gateApprovalAuthorityDefault = []string{ActorUser}

// GateApprovalAuthority returns the actors allowed to release a wait_human gate.
//
// Opt an agent in by setting MUXCODE_GATE_AUTHORITY_ROLES (comma-separated) in
// the muxcode config file — an arc meant to run unattended needs it:
//
//	MUXCODE_GATE_AUTHORITY_ROLES=user,auto
//
// Setting it to the empty string denies every actor, so every run parks at its
// first gate. That is a legitimate configuration: a session where no graph may
// reach a mutation at all.
//
// The value is read from the CONFIG FILE and deliberately not from the process
// environment. Read from the environment, the control was self-service: the
// variable is read at approve time from the caller's own env, so any agent could
// prefix it to the very command it had just been refused
// (`MUXCODE_GATE_AUTHORITY_ROLES=user,build muxcode graph approve …`) and let
// itself through. Withholding the variable's name from the deny message was the
// only thing standing in the way, and CLAUDE.md names it anyway — obscurity, not
// a control. A config file is a persistent, visible, auditable edit rather than
// a per-invocation prefix, so the opt-in stays where it belongs: with the user.
//
// In a SEALED process the answer is the sealed list intersected with the
// configured one, so the authority may be narrowed while the daemon runs but
// never widened. Locking gates down must take effect at once; opening them up
// is the move an agent would make, and it needs a daemon restart — itself a
// logged event. See SealGateAuthority for why the seal, not this read, is the
// control.
func GateApprovalAuthority() []string {
	current := configuredGateAuthority()
	gateSealMu.RLock()
	sealed, isSealed := sealedGateRoles, gateAuthoritySealed
	gateSealMu.RUnlock()
	if !isSealed {
		return current
	}
	return intersectRoles(sealed, current)
}

// configuredGateAuthority resolves the list as the config files currently say.
func configuredGateAuthority() []string {
	if v, ok := GateAuthorityConfigured(); ok {
		return splitTrimmed(v)
	}
	return gateApprovalAuthorityDefault
}

// A sealed list, and whether one was ever sealed — a sealed-empty list denies
// everyone and must not read as "never sealed".
var (
	gateSealMu          sync.RWMutex
	sealedGateRoles     []string
	gateAuthoritySealed bool
	sealedSelfApproval  []string
)

// GateSelfApprovalKey names the roles that may approve gates on runs they
// launched themselves — the opt-in that makes an agent-launched loop such as
// 55-defect-backlog-loop autonomous (user decision, 2026-11-13). Read and
// sealed exactly like the gate authority: config file only, frozen at daemon
// start, narrowable but never widenable mid-session. A role still needs the gate
// authority itself; this lifts only the self-approval refusal.
const GateSelfApprovalKey = "MUXCODE_GATE_SELF_APPROVAL_ROLES"

// holdReleaseOptedIn reports whether an agent may release an unverified hold:
// it holds the gate authority and the user's self-approval opt-in names it.
func holdReleaseOptedIn(actor string) bool {
	return actor != ActorUser && CheckGateApprovalAuthority(actor, nil) == "" && selfApprovalGranted(actor)
}

func selfApprovalGranted(actor string) bool {
	for _, r := range GateSelfApprovalRoles() {
		if NormalizeBusRole(r) == actor {
			return true
		}
	}
	return false
}

func configuredSelfApproval() []string {
	for _, path := range gateAuthorityConfigPaths() {
		if v, ok := readGateConfigKey(path, GateSelfApprovalKey); ok {
			return splitTrimmed(v)
		}
	}
	return nil
}

// GateSelfApprovalRoles is the self-approval opt-in as this process may honour
// it: configured, intersected with the seal in a sealed process.
func GateSelfApprovalRoles() []string {
	current := configuredSelfApproval()
	gateSealMu.RLock()
	sealed, isSealed := sealedSelfApproval, gateAuthoritySealed
	gateSealMu.RUnlock()
	if !isSealed {
		return current
	}
	return intersectRoles(sealed, current)
}

// SealGateAuthority freezes the gate authority for this process's lifetime and
// returns what it sealed. The daemon calls it once at startup, before its poll
// loop; every other process leaves it unsealed and reads the config directly.
//
// Sealing is what turns the authority from a setting into a control. Every
// input configuredGateAuthority reads is reachable by the agent being checked:
// it can edit .muxcode/config, and os.UserHomeDir consults $HOME, so
// `HOME=/tmp/mine muxcode graph approve …` still selects a file the agent wrote
// — the same shape as the $MUXCODE_CONFIG hole closed in 31a2ca4, one variable
// over. No same-uid process can be denied that, so the answer is not a file the
// agent cannot reach but a read the agent cannot influence: the daemon resolves
// the list once, in a process it did not launch and whose environment it did not
// supply, and gateApprovalHolds decides the release on that.
func SealGateAuthority() []string {
	roles := configuredGateAuthority()
	self := configuredSelfApproval()
	gateSealMu.Lock()
	sealedGateRoles, gateAuthoritySealed, sealedSelfApproval = roles, true, self
	gateSealMu.Unlock()
	return append([]string(nil), roles...)
}

// intersectRoles keeps the sealed spelling of every role the current list also
// grants, comparing normalized so an alias is not mistaken for a second grant.
func intersectRoles(sealed, current []string) []string {
	granted := make(map[string]bool, len(current))
	for _, r := range current {
		granted[NormalizeBusRole(r)] = true
	}
	out := []string{}
	for _, r := range sealed {
		if granted[NormalizeBusRole(r)] {
			out = append(out, r)
		}
	}
	return out
}

// GateAuthorityConfigured reads the gate authority override from the muxcode
// config file, reporting whether it was set at all — an empty value is a
// meaningful setting (deny everyone) and must be distinguishable from absent.
//
// The file is parsed here rather than through GetShellConfig because that
// helper ends its loop with "only include if not already set (env takes
// precedence)". Deferring to the environment is right for ordinary settings and
// exactly wrong for this one: the environment is the untrusted input the check
// exists to ignore, and routing through it would let a caller suppress the
// configured value simply by exporting the same name.
func GateAuthorityConfigured() (string, bool) {
	for _, path := range gateAuthorityConfigPaths() {
		if v, ok := readGateAuthorityFile(path); ok {
			return v, true
		}
	}
	return "", false
}

// gateAuthorityConfigPaths lists, in precedence order, the files that may carry
// the gate authority. It is a variable only so tests can point it at a scratch
// file; nothing in production reassigns it.
//
// Deliberately NOT ResolveConfigPath: that honours $MUXCODE_CONFIG, so the file
// consulted is chosen by the caller's environment. An agent refused a gate could
// write its own config and re-run with `MUXCODE_CONFIG=/tmp/x muxcode graph
// approve …` — the same self-authorization the env read allowed, one step
// removed. The path must be fixed for the value to mean anything.
var gateAuthorityConfigPaths = defaultGateAuthorityConfigPaths

func defaultGateAuthorityConfigPaths() []string {
	paths := []string{".muxcode/config"}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths, filepath.Join(home, ".config", "muxcode", "config"))
	}
	return paths
}

func readGateAuthorityFile(path string) (string, bool) {
	return readGateConfigKey(path, "MUXCODE_GATE_AUTHORITY_ROLES")
}

// readGateConfigKey reads one key from a config file, never the environment —
// the same rule GateAuthorityConfigured documents, shared by every gate key.
func readGateConfigKey(path, want string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimPrefix(strings.TrimSpace(line), "export ")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, found := strings.Cut(line, "=")
		if !found || strings.TrimSpace(key) != want {
			continue
		}
		return StripQuotes(strings.TrimSpace(val)), true
	}
	return "", false
}

// CheckGateApprovalAuthority returns a deny message if actor may not release a
// gate on run, or "" if the approval is allowed.
//
// Two rules, and the second survives the first being widened: the actor must
// hold the authority, and an agent may not approve a gate on a run it created.
// Self-approval is the shape the incident took — the same autonomous process on
// both ends — so opting an agent into the authority must not also opt it into
// rubber-stamping its own work. A person approving their own run is the normal
// path and is never refused. The one exception is the user's own opt-in,
// GateSelfApprovalKey, which lifts the second rule for the roles it names.
//
// ActorAutoApprove is refused whatever the list says: it is the daemon's
// recorded approver, which approvalDenial judges by autoApproveDenial, and an
// agent naming itself that (AGENT_ROLE=auto-approve) must not pass for it.
//
// ActorUnknown is refused whatever the list says. It means the ancestry probe
// failed, and BusActorVerified fails closed to it precisely so that callers
// gating on humanness refuse; honouring it from a configured list would make
// sabotaging `ps` a way to open every gate.
//
// The deny message deliberately does not name the env var that would lift it.
// MUXCODE_GATE_AUTHORITY_ROLES is read at approve time from the caller's own
// environment, so an agent handed that string can self-authorize by prefixing
// it to the command it was just refused. The opt-in is documented for the USER,
// in docs/configuration.md, where it belongs.
func CheckGateApprovalAuthority(actor string, run *GraphRun) string {
	if actor == ActorUnknown {
		return "gate approvals need an identified approver, and who is acting could not be established. " +
			"Report that the gate is waiting and let the user release it."
	}
	if actor == ActorAutoApprove {
		return "auto-approve is the daemon's own approver on a run the user launched with gate auto-approval — " +
			"no command may approve as it. Report that the gate is waiting and let the user release it."
	}
	actor = NormalizeBusRole(actor)
	authorized := GateApprovalAuthority()
	permitted := false
	for _, allowed := range authorized {
		if NormalizeBusRole(allowed) == actor {
			permitted = true
			break
		}
	}
	if !permitted {
		who := "no actor is authorized"
		if len(authorized) > 0 {
			who = "only " + strings.Join(authorized, ", ") + " may"
		}
		return fmt.Sprintf(
			"releasing a wait_human gate is user-initiated: %s may not approve one (%s). "+
				"Report that the gate is waiting and let the user release it.",
			actor, who)
	}
	if run != nil && actor != ActorUser && actor == NormalizeBusRole(run.CreatedBy) && !selfApprovalGranted(actor) {
		return fmt.Sprintf(
			"%s created run %s and may not approve its own gate: a run that raises a gate and releases it "+
				"has no human in the loop. Report that the gate is waiting and let the user release it.",
			actor, run.ID)
	}
	return ""
}
