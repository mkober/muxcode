package bus

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// DialectAgy marks a ToolEvent folded in from Antigravity CLI's hook shape.
const DialectAgy = "agy"

// AgyContext is the turn context an agy event carries beyond the Claude shape.
// StepIdx is the transcript step_index of the call's result step (measured
// 2026-12-18); HasStep is false when the event named none. Cwd is the agent's
// working directory — the event's cwd, else its first workspace path — never
// the hook's own, which agy sets to the directory holding hooks.json. CallID
// is the tool call's id, the same in PreToolUse and PostToolUse.
type AgyContext struct {
	StepIdx        int
	HasStep        bool
	ConversationID string
	Cwd            string
	CallID         string
}

// ProvenanceKey keys a call's run provenance from PreToolUse to its result:
// the tool_use_id, else an agy call's own id. An agy id is kept out of
// ToolUseID, which a history row's witness reads, so it is namespaced here
// instead of colliding with a Claude or Codex id.
func (ev *ToolEvent) ProvenanceKey() string {
	if ev.ToolUseID != "" || ev.Agy == nil || ev.Agy.CallID == "" {
		return ev.ToolUseID
	}
	return "agy-" + ev.Agy.CallID
}

// agyPayload is agy's hook stdin (agy 1.6.0, measured live; MUX-017), and the
// only place its field names appear. camelCase throughout, where Claude and
// gemini use snake_case — which is how IsAgyHookPayload tells them apart.
type agyPayload struct {
	HookEventName  string   `json:"hookEventName"`
	ConversationID string   `json:"conversationId"`
	TranscriptPath string   `json:"transcriptPath"`
	Cwd            string   `json:"cwd"`
	WorkspacePaths []string `json:"workspacePaths"`
	StepIdx        *int     `json:"stepIdx"`
	ToolCall       *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Args struct {
			CommandLine string `json:"CommandLine"`
			Path        string `json:"Path"`
			Content     string `json:"Content"`
			Target      string `json:"Target"`
			Replacement string `json:"Replacement"`
		} `json:"args"`
	} `json:"toolCall"`
}

// decodeAgyPayload is the one reader of agy's hook stdin. ok is false for
// anything that is not a JSON object naming an agy hook event.
func decodeAgyPayload(data []byte) (p agyPayload, ok bool) {
	if json.Unmarshal(data, &p) != nil || p.HookEventName == "" {
		return agyPayload{}, false
	}
	return p, true
}

// IsAgyHookPayload reports whether data is an agy hook event.
func IsAgyHookPayload(data []byte) bool {
	_, ok := decodeAgyPayload(data)
	return ok
}

// agyClaudeTools maps agy's native tool names to the Claude names the guard,
// analyze and bash hooks match on.
var agyClaudeTools = map[string]string{
	"run_command": "Bash",
	"write_file":  "Write",
	"edit_file":   "Edit",
	"read_file":   "Read",
	"search_web":  "WebSearch",
}

// parseAgyEvent folds an agy event into the Claude shape: tool name mapped,
// the command, path, content and old and new strings filled, and a relative
// path resolved against the agent's working directory.
func parseAgyEvent(data []byte) (*ToolEvent, error) {
	p, ok := decodeAgyPayload(data)
	if !ok {
		return nil, errors.New("not an agy hook event")
	}
	ctx := &AgyContext{ConversationID: p.ConversationID, Cwd: p.Cwd}
	if ctx.Cwd == "" && len(p.WorkspacePaths) > 0 {
		ctx.Cwd = p.WorkspacePaths[0]
	}
	if p.StepIdx != nil {
		ctx.StepIdx, ctx.HasStep = *p.StepIdx, true
	}
	ev := &ToolEvent{HookEventName: p.HookEventName, TranscriptPath: p.TranscriptPath, Dialect: DialectAgy, Agy: ctx}
	if tc := p.ToolCall; tc != nil {
		ctx.CallID = tc.ID
		ev.ToolName = tc.Name
		if name, ok := agyClaudeTools[tc.Name]; ok {
			ev.ToolName = name
		}
		ev.ToolInput = ToolInput{
			Command:   tc.Args.CommandLine,
			FilePath:  agyResolvePath(tc.Args.Path, ctx.Cwd),
			Content:   tc.Args.Content,
			OldString: tc.Args.Target,
			NewString: tc.Args.Replacement,
		}
	}
	return ev, nil
}

func agyResolvePath(path, cwd string) string {
	if path == "" || filepath.IsAbs(path) || cwd == "" {
		return path
	}
	return filepath.Join(cwd, path)
}

// AgyWorkDir is the directory an agy event's hook should act in — the agent's
// working directory — or "" for any other dialect.
func (ev *ToolEvent) AgyWorkDir() string {
	if ev.Agy == nil {
		return ""
	}
	return ev.Agy.Cwd
}

// AgyGuardAllow is the guard's answer to an agy event it does not refuse,
// including one it cannot parse (MUX-017 M2): agy reads any other output, or
// a non-zero exit, as a failed hook and runs the tool anyway.
const AgyGuardAllow = `{"decision":"allow"}`

// AgyEmptyAnswer is valid output for every other agy hook event.
const AgyEmptyAnswer = "{}"

// FormatAgyGuardDeny is an agy guard refusal, printed with exit 0.
func FormatAgyGuardDeny(reason string) string {
	data, _ := json.Marshal(map[string]string{"decision": "deny", "reason": reason})
	return string(data)
}

// AgyTurn reads the hook event name and conversation of an agy PreInvocation
// or Stop payload; both are "" for input that is not one.
func AgyTurn(data []byte) (event, conversation, cwd string) {
	p, _ := decodeAgyPayload(data)
	if cwd = p.Cwd; cwd == "" && len(p.WorkspacePaths) > 0 {
		cwd = p.WorkspacePaths[0]
	}
	return p.HookEventName, p.ConversationID, cwd
}

// --- Pending run_command calls ---
//
// agy writes a run_command's result step to the transcript only after its
// PostToolUse hook returns (measured 2026-12-18), so the outcome cannot be
// read there. PostToolUse records the call; the next PreInvocation or Stop,
// by which time the step is on disk, resolves it.

type agyPendingCall struct {
	Step         int    `json:"step"`
	CallID       string `json:"call_id"`
	Command      string `json:"command"`
	Conversation string `json:"conversation"`
	Transcript   string `json:"transcript"`
	Cwd          string `json:"cwd"`
	TS           int64  `json:"ts"`
}

func agyPendingPath(session, role string) string {
	return filepath.Join(BusDir(session), "agy-pending", NormalizeBusRole(role)+".jsonl")
}

// withAgyPendingLock runs fn holding an exclusive lock on role's pending file.
func withAgyPendingLock(session, role string, fn func(path string) error) error {
	path := agyPendingPath(session, role)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	return fn(path)
}

// RecordAgyPending records an agy run_command PostToolUse for later
// resolution. It never reads the transcript, so it returns at once. A call
// naming no step or transcript can never be resolved: it gets a lifecycle row
// and no record.
func RecordAgyPending(session, role string, ev *ToolEvent) error {
	if ev.Agy == nil || ev.ToolInput.Command == "" {
		return nil
	}
	if !ev.Agy.HasStep || ev.TranscriptPath == "" {
		LogLifecycle(session, "warn", "hook", "agy-call-unresolvable",
			fmt.Sprintf("%s: %q named no step or transcript — no history row can be written", role, firstLineOf(ev.ToolInput.Command)))
		return nil
	}
	line, err := json.Marshal(agyPendingCall{
		Step: ev.Agy.StepIdx, CallID: ev.Agy.CallID, Command: ev.ToolInput.Command, Conversation: ev.Agy.ConversationID,
		Transcript: ev.TranscriptPath, Cwd: ev.Agy.Cwd, TS: time.Now().Unix(),
	})
	if err != nil {
		return err
	}
	return withAgyPendingLock(session, role, func(path string) error {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.Write(append(line, '\n'))
		return err
	})
}

// ResolveAgyPending resolves role's pending calls whose result step is now in
// the transcript, removing each so it is resolved exactly once, and returns
// them as PostToolUse Bash events carrying the transcript's exit code — never
// the payload's error field. With nothing pending it reads no transcript.
//
// final is the Stop event: a call of that conversation still without a result
// step and exit code is dropped with an `agy-call-unresolved` row and no
// history row, never a guessed outcome. Before Stop it stays pending.
//
// Calls are returned only once the pending file no longer holds them: if the
// rewrite fails, nothing is returned and an `agy-pending-unwritable` row is
// logged, so a call is never fired now and again on the next resolve.
func ResolveAgyPending(session, role, conversation string, final bool) []*ToolEvent {
	if info, err := os.Stat(agyPendingPath(session, role)); err != nil || info.Size() == 0 {
		return nil
	}
	var resolved []*ToolEvent
	err := withAgyPendingLock(session, role, func(path string) error {
		calls, unparsed, err := readAgyPending(path)
		if err != nil {
			return err
		}
		var keep []agyPendingCall
		for _, c := range calls {
			if code, output, ok := agyStepLookup(c.Transcript, c.Step); ok {
				resolved = append(resolved, c.event(code, output))
				continue
			}
			if final && (conversation == "" || c.Conversation == conversation) {
				LogLifecycle(session, "warn", "hook", "agy-call-unresolved",
					fmt.Sprintf("%s: step %d %q has no result with an exit code in %s at Stop — no history row written",
						role, c.Step, firstLineOf(c.Command), c.Transcript))
				continue
			}
			keep = append(keep, c)
		}
		return writeAgyPending(path, keep, unparsed)
	})
	if err != nil {
		LogLifecycle(session, "error", "hook", "agy-pending-unwritable",
			fmt.Sprintf("%s: %d resolved call(s) withheld, pending file not rewritten: %v", role, len(resolved), err))
		return nil
	}
	return resolved
}

// readAgyPending returns the pending calls and, verbatim, any line that does
// not parse as one. A read error is returned, never read as an empty queue:
// the rewrite that follows would delete every queued call.
func readAgyPending(path string) (calls []agyPendingCall, unparsed []string, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" {
			continue
		}
		var c agyPendingCall
		if json.Unmarshal([]byte(line), &c) == nil {
			calls = append(calls, c)
		} else {
			unparsed = append(unparsed, line)
		}
	}
	return calls, unparsed, nil
}

// writeAgyPending replaces the pending file with calls and the unparsed lines
// kept as they were, atomically — a temp file renamed over it — so a failed
// write leaves the old file whole.
func writeAgyPending(path string, calls []agyPendingCall, unparsed []string) error {
	if len(calls) == 0 && len(unparsed) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	var b strings.Builder
	for _, c := range calls {
		line, _ := json.Marshal(c)
		b.Write(line)
		b.WriteByte('\n')
	}
	for _, line := range unparsed {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// event renders a resolved call as the PostToolUse Bash event hookBash would
// have handled: the command, the transcript's exit code and output. Its
// transcript path and step are the history row's witness (historyWitness).
func (c agyPendingCall) event(code, output string) *ToolEvent {
	resp, _ := json.Marshal(map[string]string{"stdout": output})
	return &ToolEvent{
		HookEventName:  postToolUseEvent,
		ToolName:       "Bash",
		ToolInput:      ToolInput{Command: c.Command},
		RawExitCode:    code,
		ToolResponse:   resp,
		TranscriptPath: c.Transcript,
		Dialect:        DialectAgy,
		Agy:            &AgyContext{StepIdx: c.Step, HasStep: true, ConversationID: c.Conversation, Cwd: c.Cwd, CallID: c.CallID},
	}
}

// agyStepLookup is AgyResultStep, a variable so tests can count reads.
var agyStepLookup = AgyResultStep

// agyCommandOutput introduces a result step's command output (measured).
const agyCommandOutput = "Command output:"

// AgyResultStep reads the transcript step at step_index step and returns its
// exit code and command output. ok is false unless that step is on disk as a
// GENERIC result carrying exit_code.
func AgyResultStep(path string, step int) (exitCode, output string, ok bool) {
	s := readAgyStep(path, step)
	if !s.result || s.exitCode == "" {
		return "", "", false
	}
	return s.exitCode, s.output, true
}

// agyStep is what an agy transcript records about one step: whether it exists,
// whether it is a tool result (GENERIC) and its status, exit code and command
// output, and — for a result — the tool call that issued it.
type agyStep struct {
	found    bool
	kind     string
	result   bool
	status   string
	exitCode string // "" when the step carries no exit_code
	output   string
	callName string // the issuing call's tool name; "" when none is found
	command  string // the issuing call's CommandLine
}

// readAgyStep is the one reader of an agy transcript, shared by pending-call
// resolution (AgyResultStep) and the history-row witness (scanAgyWitness). It
// streams the file a line at a time — the transcript grows for the whole
// conversation — and stops at the step whose step_index is step.
//
// A result step is tied to its call by position (measured 2026-12-18): the
// k-th GENERIC step after a PLANNER_RESPONSE is the result of that response's
// k-th tool call, since a transcript tool call carries no id.
func readAgyStep(path string, step int) agyStep {
	f, err := os.Open(path)
	if err != nil {
		return agyStep{}
	}
	defer f.Close()
	type toolCall struct {
		Name string `json:"name"`
		Args struct {
			CommandLine string `json:"CommandLine"`
		} `json:"args"`
	}
	var calls []toolCall
	resultsSince := 0
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		var s struct {
			StepIndex *int        `json:"step_index"`
			Type      string      `json:"type"`
			Status    string      `json:"status"`
			ExitCode  interface{} `json:"exit_code"`
			Content   string      `json:"content"`
			ToolCalls []toolCall  `json:"tool_calls"`
		}
		if json.Unmarshal(line, &s) == nil && s.StepIndex != nil {
			if *s.StepIndex == step {
				out := agyStep{found: true, kind: s.Type, result: s.Type == "GENERIC", status: s.Status}
				if !out.result {
					return out
				}
				out.exitCode = interfaceToString(s.ExitCode)
				out.output = s.Content
				if _, after, found := strings.Cut(out.output, agyCommandOutput); found {
					out.output = after
				}
				out.output = strings.TrimSpace(out.output)
				if resultsSince < len(calls) {
					out.callName, out.command = calls[resultsSince].Name, calls[resultsSince].Args.CommandLine
				}
				return out
			}
			switch s.Type {
			case "PLANNER_RESPONSE":
				calls, resultsSince = s.ToolCalls, 0
			case "GENERIC":
				resultsSince++
			}
		}
		if err != nil {
			return agyStep{}
		}
	}
}

// firstLineOf is s up to its first newline, for log rows.
func firstLineOf(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
