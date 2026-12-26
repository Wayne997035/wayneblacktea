package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/playbook"
	"github.com/Wayne997035/wayneblacktea/v2/internal/proposal"
	"github.com/labstack/echo/v4"
)

// TestWireHandlers_ProposalAcceptsPlaybook drives the handler production wiring
// builds: accepting a playbook proposal must leave a row in the bundle's
// playbook store. [F1224-248]
func TestWireHandlers_ProposalAcceptsPlaybook(t *testing.T) {
	stores := newRuntimeWiringStores(t)
	ctx := context.Background()
	p, err := stores.Proposal().Create(ctx, proposal.CreateParams{
		Type:    proposal.TypePlaybook,
		Payload: []byte(`{"trigger_pattern":"when wired","action_template":"do Y"}`),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	h := wireHandlers(stores, aiWiring{}, "test-key", nil, nil, nil, nil).proposal

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/proposals/"+p.ID.String()+"/confirm",
		strings.NewReader(`{"action":"accept"}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(req, rec)
	c.SetParamNames("id")
	c.SetParamValues(p.ID.String())
	if err := h.ConfirmProposal(c); err != nil {
		t.Fatalf("ConfirmProposal: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}

	books, err := stores.Playbook().List(ctx, playbook.ListParams{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(books) != 1 || books[0].TriggerPattern != "when wired" {
		t.Fatalf("playbooks = %+v, want the accepted one", books)
	}
}
