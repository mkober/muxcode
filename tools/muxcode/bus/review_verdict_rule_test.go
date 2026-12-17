package bus

import (
	"strconv"
	"strings"
	"testing"
)

// reviewerVerdictRule and editorVerdictRule are the MUX-245 sentences the
// shipped definitions must carry: the rule is prose only (user decision,
// 2026-12-04), so its presence is all a test can hold.
const (
	reviewerVerdictRule = "where the two verdicts disagree, the reviewer's verdict stands until a new review says otherwise"
	editorVerdictRule   = "are not weighed against each other: the review stands until a new review says otherwise"
)

// verdictRuleProblems reports each wanted sentence missing from def, compared
// with whitespace collapsed so a re-wrapped paragraph still matches.
func verdictRuleProblems(def string, wants ...string) []string {
	text := strings.Join(strings.Fields(def), " ")
	var problems []string
	for _, want := range wants {
		if !strings.Contains(text, want) {
			problems = append(problems, "lacks "+strconv.Quote(want))
		}
	}
	return problems
}

// TestAgentDefinitionsStateTheReviewVerdictRule pins MUX-245: the reviewer's
// verdict outranks the author's own, and edit acts on the review.
func TestAgentDefinitionsStateTheReviewVerdictRule(t *testing.T) {
	for _, p := range verdictRuleProblems(shippedAgentDefinition(t, "code-reviewer"), reviewerVerdictRule) {
		t.Errorf("agents/code-reviewer.md: %s", p)
	}
	for _, p := range verdictRuleProblems(shippedAgentDefinition(t, "code-editor"), editorVerdictRule) {
		t.Errorf("agents/code-editor.md: %s", p)
	}
}

// TestVerdictRuleProblemsRejectsADefinitionWithoutTheRule is the negative
// control: the shipped reviewer definition with the rule's sentence cut out
// must be rejected, so the pin above cannot pass on a definition that lost it.
//
// muxcode:control
func TestVerdictRuleProblemsRejectsADefinitionWithoutTheRule(t *testing.T) {
	shipped := strings.Join(strings.Fields(shippedAgentDefinition(t, "code-reviewer")), " ")
	doctored := strings.ReplaceAll(shipped, reviewerVerdictRule, "")
	if doctored == shipped {
		t.Fatal("fixture: the rule's sentence was not in the shipped definition to remove")
	}
	if len(verdictRuleProblems(doctored, reviewerVerdictRule)) == 0 {
		t.Error("a reviewer definition without the verdict rule was accepted")
	}
}
