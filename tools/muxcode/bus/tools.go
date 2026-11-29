package bus

import (
	"strings"
)

// BuildToolDefs returns tool definitions for the Ollama API based on a role's
// allowed tools. Only tools that the role is permitted to use are included.
func BuildToolDefs(role string) []ToolDef {
	patterns := ResolveTools(role)
	if len(patterns) == 0 {
		return nil
	}

	var defs []ToolDef

	// Check which tool categories are allowed
	hasBash := hasToolPattern(patterns, "Bash")
	hasRead := hasToolPattern(patterns, "Read")
	hasGlob := hasToolPattern(patterns, "Glob")
	hasGrep := hasToolPattern(patterns, "Grep")
	hasWrite := hasToolPattern(patterns, "Write")
	hasEdit := hasToolPattern(patterns, "Edit")

	if hasBash {
		defs = append(defs, ToolDef{
			Type: "function",
			Function: ToolDefFunction{
				Name:        "bash",
				Description: "Execute a bash command and return its output. Use for git operations, file manipulation, and running tools.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"command": map[string]interface{}{
							"type":        "string",
							"description": "The bash command to execute",
						},
					},
					"required": []string{"command"},
				},
			},
		})
	}

	if hasRead {
		defs = append(defs, ToolDef{
			Type: "function",
			Function: ToolDefFunction{
				Name:        "read_file",
				Description: "Read the contents of a file. Returns the file content as text.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"path": map[string]interface{}{
							"type":        "string",
							"description": "Absolute path to the file to read",
						},
					},
					"required": []string{"path"},
				},
			},
		})
	}

	if hasGlob {
		defs = append(defs, ToolDef{
			Type: "function",
			Function: ToolDefFunction{
				Name:        "glob",
				Description: "Find files matching a glob pattern. Returns matching file paths. Uses single * per directory level (** is not supported).",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"pattern": map[string]interface{}{
							"type":        "string",
							"description": "Glob pattern to match files (e.g. 'src/*.ts', '*.go'). Use single * per directory level.",
						},
					},
					"required": []string{"pattern"},
				},
			},
		})
	}

	if hasGrep {
		defs = append(defs, ToolDef{
			Type: "function",
			Function: ToolDefFunction{
				Name:        "grep",
				Description: "Search file contents using grep. Returns matching lines with file paths and line numbers.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"pattern": map[string]interface{}{
							"type":        "string",
							"description": "Regular expression pattern to search for",
						},
						"path": map[string]interface{}{
							"type":        "string",
							"description": "File or directory to search in (default: current directory)",
						},
					},
					"required": []string{"pattern"},
				},
			},
		})
	}

	if hasWrite {
		defs = append(defs, ToolDef{
			Type: "function",
			Function: ToolDefFunction{
				Name:        "write_file",
				Description: "Write content to a file, creating it if needed or overwriting if it exists.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"path": map[string]interface{}{
							"type":        "string",
							"description": "Absolute path to the file to write",
						},
						"content": map[string]interface{}{
							"type":        "string",
							"description": "Content to write to the file",
						},
					},
					"required": []string{"path", "content"},
				},
			},
		})
	}

	if hasEdit {
		defs = append(defs, ToolDef{
			Type: "function",
			Function: ToolDefFunction{
				Name:        "edit_file",
				Description: "Replace a specific string in a file. The old_string must be unique in the file.",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"path": map[string]interface{}{
							"type":        "string",
							"description": "Absolute path to the file to edit",
						},
						"old_string": map[string]interface{}{
							"type":        "string",
							"description": "The exact string to find and replace",
						},
						"new_string": map[string]interface{}{
							"type":        "string",
							"description": "The replacement string",
						},
					},
					"required": []string{"path", "old_string", "new_string"},
				},
			},
		})
	}

	return defs
}

// hasToolPattern checks if any pattern in the list grants access to a tool type.
func hasToolPattern(patterns []string, toolType string) bool {
	for _, p := range patterns {
		if p == toolType {
			return true
		}
		if toolType == "Bash" && strings.HasPrefix(p, "Bash(") {
			return true
		}
	}
	return false
}

// IsToolAllowed checks if a specific tool invocation is permitted by the
// resolved tool patterns for a role. For Bash tools, it matches the command
// against Bash(...) glob patterns. For other tools (Read, Glob, Grep, Write,
// Edit), it checks if the tool type appears in the patterns.
func IsToolAllowed(toolName string, command string, patterns []string) bool {
	switch toolName {
	case "bash":
		return isBashAllowed(command, patterns)
	case "read_file":
		return hasToolPattern(patterns, "Read")
	case "glob":
		return hasToolPattern(patterns, "Glob")
	case "grep":
		return hasToolPattern(patterns, "Grep")
	case "write_file":
		return hasToolPattern(patterns, "Write")
	case "edit_file":
		return hasToolPattern(patterns, "Edit")
	default:
		return false
	}
}

// isBashAllowed checks if a bash command is permitted by the tool patterns:
// it must be a plain command (plainRest) that matches a Bash(pattern) entry,
// where * matches any characters including spaces.
//
// The plain test comes first because the glob's * also spans `;`, `|`, `&&`
// and newlines, so `Bash(git status*)` admitted `git status; git push` — and
// this allowlist is the only gate on the local-LLM road, which has no
// PreToolUse guard (MUX-197, decision D2).
func isBashAllowed(command string, patterns []string) bool {
	if _, plain := plainRest(command); !plain {
		return false
	}
	for _, p := range patterns {
		if !strings.HasPrefix(p, "Bash(") || !strings.HasSuffix(p, ")") {
			continue
		}
		// Extract the inner pattern: "Bash(git *)" -> "git *"
		inner := p[5 : len(p)-1]
		if globMatch(inner, command) {
			return true
		}
	}
	return false
}

// globMatch performs glob-style pattern matching where * matches any sequence
// of characters (including spaces). This differs from filepath.Match which
// treats * as not matching path separators.
func globMatch(pattern, text string) bool {
	// Fast path: exact match
	if pattern == text {
		return true
	}

	// dp[i][j] = true if pattern[:i] matches text[:j]
	// Use simplified two-row DP for memory efficiency
	pLen := len(pattern)
	tLen := len(text)

	// prev = dp[i-1], curr = dp[i]
	prev := make([]bool, tLen+1)
	curr := make([]bool, tLen+1)

	prev[0] = true // empty pattern matches empty text

	for i := 1; i <= pLen; i++ {
		curr[0] = prev[0] && pattern[i-1] == '*'

		for j := 1; j <= tLen; j++ {
			if pattern[i-1] == '*' {
				// * matches zero chars (curr[j-1]) or one more char (prev[j])
				curr[j] = curr[j-1] || prev[j]
			} else {
				// Exact character match
				curr[j] = prev[j-1] && (pattern[i-1] == text[j-1] || pattern[i-1] == '?')
			}
		}

		prev, curr = curr, prev
		for k := range curr {
			curr[k] = false
		}
	}

	return prev[tLen]
}

// bashRefusal is the tool result for a bash call the profile refuses. It keeps
// the "not allowed by tool profile" text the harness trace classifies on, and a
// non-plain line also says why and names the plain form, so a local model does
// not retry the same shape. A trailing `2>&1` gets the exact rewrite: the
// executors already return stderr with stdout. A `graph create` refused for a
// `$` gets the JSON unicode-escape spelling (backslash, `u`, `0024`), which
// JSON decodes back to `$` — the prompt
// agent's one road to a template using `${intent}`, since it has no write tool.
func bashRefusal(command string) string {
	msg := "Error: command not allowed by tool profile: " + command
	if _, plain := plainRest(command); plain {
		return msg
	}
	msg += " — not a plain command: one command per call, with no ; | & ` $ < > or newline (only a leading `cd <dir> &&` is allowed)."
	trimmed := strings.TrimSpace(command)
	if strings.HasPrefix(trimmed, "muxcode graph create") && strings.Contains(trimmed, "$") {
		return msg + " In the --json, spell each `$` as `\\u0024` — JSON decodes it back, so `\\u0024{intent}` is stored as `${intent}`."
	}
	if stripped := strings.TrimSpace(strings.TrimSuffix(trimmed, "2>&1")); stripped != trimmed {
		if _, plain := plainRest(stripped); plain {
			return msg + " Run `" + stripped + "` instead — the result already includes stderr."
		}
	}
	return msg + " Run each command as its own call, and write files with the write_file tool."
}
