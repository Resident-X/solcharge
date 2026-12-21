package ha

import "slices"

// The word functions of a preview, today's plan and a refusal, for the test
// that runs every sentence the program writes through the plain-words guard.
var (
	PreviewWords        = previewWords
	TodayWords          = todayWords
	GridWords           = gridWords
	ViewOf              = viewOf
	PolicyPreview       = policyPreview
	AfterWords          = afterWords
	MissedDeadlineWords = missedDeadlineWords
)

// RefusedWords is the answer's text for a refusal with these reasons.
func RefusedWords(reasons []string) string { return wordsOf(answer{Reasons: reasons}) }

// CommandKinds are the kinds of command a person can send, read from the
// code's own sources: each request command, the policy change, and each plain
// control (as "control:" and its key). A preview is a flag on the request and
// policy kinds.
func CommandKinds() []string {
	var out []string
	for k := range fieldsOf {
		out = append(out, "request:"+k)
	}
	out = append(out, "policy")
	for _, k := range plainControls {
		out = append(out, "control:"+k)
	}
	slices.Sort(out)
	return out
}
