package main

import (
	"slices"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v3/internal/proposal"
)

// [F1224-697] the production copy loops over this list, so a type missing from
// it is silently not copied.
func TestKnownProposalTypes_IncludesConceptStatus(t *testing.T) {
	if !slices.Contains(knownProposalTypes, proposal.TypeConceptStatus) {
		t.Errorf("knownProposalTypes = %v, want %q included", knownProposalTypes, proposal.TypeConceptStatus)
	}
}
