package main

import "github.com/Resident-X/solcharge/internal/core/plain"

// The words of the kept-policy alert, apart from the command-line text so the
// sentence scan reads them (OBL-USABILITY-001.C1, OBL-USABILITY-001.C2).
// keptPolicyInForce and keptPolicyReplace end it: what is in force and what the
// owner does about it, one sentence each.
const (
	keptPolicyInForce = "The installation configuration's standing policy is in force"
	keptPolicyReplace = "Send a policy change to replace it"
)

// keptPolicyUnreadable is the alert for a kept policy that holds nothing to
// judge.
func keptPolicyUnreadable() string {
	return plain.Sentences("The standing policy you last saved cannot be read", keptPolicyInForce, keptPolicyReplace)
}

// keptPolicyUnfit is the alert for a kept policy refused for probs.
func keptPolicyUnfit(probs []string) string {
	words := append([]string{"Your last saved standing policy no longer fits the installation configuration"}, probs...)
	return plain.Sentences(append(words, keptPolicyInForce, keptPolicyReplace)...)
}
