package safetext

import "regexp"

// PromptFenceRe exposes the compiled rule of one family to the external test
// package so tests can assert that neutralised output no longer matches it.
// [F1213-63]
func PromptFenceRe(f Fence) *regexp.Regexp { return promptFenceRes[f] }
