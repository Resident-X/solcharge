package ha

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
