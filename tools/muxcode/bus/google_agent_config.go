package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// GeneratedMarker opens every agent and prompt file muxcode writes for agy and
// gemini. A file at that path without it is the user's: muxcode never
// overwrites it and refuses that role's launch instead (MUX-017 M1).
const GeneratedMarker = "<!-- muxcode:generated — rewritten on every launch; remove this line to keep the file as your own -->"

// ErrAgentConfigRefused marks a WriteAgentConfig failure that must stop the
// launch, not just warn: the file in the way belongs to the user, or is one
// muxcode cannot merge into without destroying it.
var ErrAgentConfigRefused = errors.New("agent config refused")

// writeOwnedFile writes content to path, creating its directory, unless path
// already exists without GeneratedMarker. An unchanged file is not rewritten.
func writeOwnedFile(path string, content []byte) error {
	existing, err := os.ReadFile(path)
	switch {
	case err == nil && !bytes.Contains(existing, []byte(GeneratedMarker)):
		return fmt.Errorf("%s exists and was not written by muxcode; move it aside to launch this role: %w", path, ErrAgentConfigRefused)
	case err == nil && bytes.Equal(existing, content):
		return nil
	case err != nil && !os.IsNotExist(err):
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, content, 0o644)
}

// translateTools translates a Claude tool profile into a CLI's native tool
// names through table, keyed by an entry's base name (`Bash(go *)` → `Bash`),
// in first-seen order, and returns the entries with no equivalent — left out,
// never passed through. A deny entry (`!Bash(...)`) is not a grant and is
// enforced by the hook guard, so it is neither translated nor reported.
func translateTools(profile []string, table map[string][]string) (tools, unmapped []string) {
	seen := map[string]bool{}
	for _, entry := range profile {
		if strings.HasPrefix(entry, "!") {
			continue
		}
		base, _, _ := strings.Cut(entry, "(")
		native, ok := table[base]
		if !ok {
			unmapped = append(unmapped, entry)
			continue
		}
		for _, t := range native {
			if !seen[t] {
				seen[t] = true
				tools = append(tools, t)
			}
		}
	}
	return tools, unmapped
}

// cdPrefixInstruction tells an agy or gemini agent what a CdPrefix profile
// grants Claude as `Bash(cd * && …)` variants: their tool lists cannot carry
// a command pattern, so it travels in the prompt instead.
const cdPrefixInstruction = "To run a command in another directory, prefix it with one `cd <dir> &&` — `cd <dir> && <command>` — rather than chaining further statements."

// roleInstructions returns the role definition's description and its body
// followed by the shared prompt — what Claude receives as --agents plus
// --append-system-prompt — and, for a CdPrefix role, cdPrefixInstruction.
// The description falls back to the role name.
func roleInstructions(role string) (description, body string) {
	description = role
	var parts []string
	if name := AgentFileName(role); name != "" {
		if file, _ := ResolveAgentFile(name, resolveInstallDir()); file != "" {
			if data, err := os.ReadFile(file); err == nil {
				fm, b := ExtractFrontmatter(string(data))
				if d := strings.Trim(fm.Description, `"'`); d != "" {
					description = d
				}
				if b = strings.TrimSpace(b); b != "" {
					parts = append(parts, b)
				}
			}
		}
	}
	if shared := strings.TrimSpace(BuildSharedPrompt(role)); shared != "" {
		parts = append(parts, shared)
	}
	if RoleCdPrefix(role) {
		parts = append(parts, cdPrefixInstruction)
	}
	return description, strings.Join(parts, "\n\n")
}

// readJSONObject parses path as a JSON object. A missing file is an empty
// object; a file that is not a JSON object is refused, naming the file, since
// rewriting it would destroy what the user put there.
func readJSONObject(path string) (map[string]json.RawMessage, error) {
	obj := map[string]json.RawMessage{}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return obj, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("%s is not a JSON object muxcode can merge its hooks into (%v); fix or move it to launch: %w", path, err, ErrAgentConfigRefused)
	}
	return obj, nil
}

// writeJSONObject writes obj indented, keys sorted, unless the file already
// holds the same JSON value.
func writeJSONObject(path string, obj map[string]json.RawMessage) error {
	data, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if existing, err := os.ReadFile(path); err == nil && jsonEqual(existing, data) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func jsonEqual(a, b []byte) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return false
	}
	ja, _ := json.Marshal(va)
	jb, _ := json.Marshal(vb)
	return bytes.Equal(ja, jb)
}
