package plain

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// MaxSentence is the most characters a sentence of the program's words may
// run to: past it a person skimming a phone has to parse it
// (OBL-USABILITY-001.C1).
const MaxSentence = 90

var (
	isoDate   = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}`)
	wattFig   = regexp.MustCompile(`(-?\d+(?:\.\d+)?) W\b`)
	kiloFig   = regexp.MustCompile(`(-?\d+(?:\.\d+)?) kW\b`)
	sentenceX = regexp.MustCompile(`[.?!]\s+`)
)

// Faults names each way a message the program writes for a person breaks the
// rules of plain words: a semicolon, a year-first date, a sentence longer than
// [MaxSentence], no full stop at its end, or a power out of the card's unit
// (a watt figure of 1000 or more, a kW figure below 1)
// (OBL-USABILITY-001.C1, OBL-USABILITY-001.C2). It is the guard the tests
// run every sentence through.
func Faults(msg string) []string {
	var out []string
	if strings.Contains(msg, ";") {
		out = append(out, "a semicolon")
	}
	if d := isoDate.FindString(msg); d != "" {
		out = append(out, "a year-first date "+d)
	}
	if !strings.HasSuffix(msg, ".") {
		out = append(out, "no full stop at its end")
	}
	for _, s := range sentenceX.Split(msg, -1) {
		if n := len([]rune(s)); n > MaxSentence {
			out = append(out, fmt.Sprintf("a sentence of %d characters, over %d: %q", n, MaxSentence, s))
		}
	}
	for _, m := range wattFig.FindAllStringSubmatch(msg, -1) {
		if v, _ := strconv.ParseFloat(m[1], 64); v >= 1000 || v <= -1000 {
			out = append(out, "a watt figure of 1000 or more: "+m[0])
		}
	}
	for _, m := range kiloFig.FindAllStringSubmatch(msg, -1) {
		if v, _ := strconv.ParseFloat(m[1], 64); v < 1 && v > -1 {
			out = append(out, "a kW figure below 1: "+m[0])
		}
	}
	return out
}
