package bus

import (
	"fmt"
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
	if name, ok := tools[ev.ToolName]; ok {
		ev.ToolName = name
	}
	ev.Dialect = DialectGemini
}

// GeminiGuardDeny is a gemini guard refusal: Gemini CLI blocks a tool call on
// exit code 2, reading the reason from stderr.
func GeminiGuardDeny(reason string) (stderr string, exitCode int) {
	return fmt.Sprintf("BLOCKED by muxcode: %s", reason), 2
}
