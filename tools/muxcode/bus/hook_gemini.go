package bus

import (
	"fmt"
	"slices"
	"strings"
)

// DialectGemini marks a ToolEvent folded in from Gemini CLI's hook shape.
const DialectGemini = "gemini"

// normalizeGemini folds a Gemini CLI event into the Claude shape, and is the
// only reader of that dialect. Per the Gemini CLI docs (unverified, MUX-017)
// its stdin uses Claude's field names — hook_event_name, tool_name, tool_input
// with command, file_path, content, old_string, new_string — so only the event
// and tool names need mapping. An event that is not BeforeTool or AfterTool is
// left untouched.
func (ev *ToolEvent) normalizeGemini() {
	events := map[string]string{"BeforeTool": "PreToolUse", "AfterTool": postToolUseEvent}
	event, ok := events[ev.HookEventName]
	if !ok {
		return
	}
	tools := map[string]string{
		"run_shell_command": "Bash",
		"write_file":        "Write",
		"replace":           "Edit",
		"read_file":         "Read",
		"read_many_files":   "Read",
		"grep_search":       "Grep",
		"glob":              "Glob",
		"google_web_search": "WebSearch",
		"web_fetch":         "WebFetch",
	}
	ev.HookEventName = event
	ev.NativeTool = ev.ToolName
	if name, ok := tools[ev.ToolName]; ok {
		ev.ToolName = name
	}
	ev.Dialect = DialectGemini
}

// CheckGeminiToolProfile refuses a gemini tool call whose native tool is
// outside the role's profile translated by geminiTools (MUX-017 M4): gemini
// runs every role under --approval-mode yolo, so this guard is the role's tool
// boundary. A role with no profile, and any event of another dialect, pass.
func CheckGeminiToolProfile(role string, ev *ToolEvent) *GuardDecision {
	if ev.Dialect != DialectGemini {
		return nil
	}
	profile := ResolveTools(role)
	if profile == nil {
		return nil
	}
	tools, _ := geminiTools(profile)
	if slices.Contains(tools, ev.NativeTool) {
		return nil
	}
	return &GuardDecision{Blocked: true, Reason: fmt.Sprintf(
		"BLOCKED: the %s role's tool profile does not allow gemini's %q tool; allowed: %s",
		role, ev.NativeTool, strings.Join(tools, ", "))}
}

// GeminiGuardDeny is a gemini guard refusal: Gemini CLI blocks a tool call on
// exit code 2, reading the reason from stderr.
func GeminiGuardDeny(reason string) (stderr string, exitCode int) {
	return fmt.Sprintf("BLOCKED by muxcode: %s", reason), 2
}
