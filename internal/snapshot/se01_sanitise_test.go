package snapshot_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wayne997035/wayneblacktea/v2/internal/snapshot"
)

// [F1127-79]
func TestSE01_SnapshotGenerator_Generate_NoRawSDKError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("request-id", "req_x")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"SECRETBODY"}}`))
	}))
	t.Cleanup(srv.Close)
	// userinfo in the base URL: the SDK's raw error string embeds the full URL.
	t.Setenv("ANTHROPIC_BASE_URL", strings.Replace(srv.URL, "http://", "http://user:s3cret@", 1))

	_, err := snapshot.NewGenerator("k").Generate(context.Background(), "slug", capDecStore{}, capGTDStore{})
	if err == nil {
		t.Fatal("err = <nil>, want API error")
	}
	got := err.Error()
	if strings.Contains(got, "SECRETBODY") {
		t.Errorf("err leaks response body SECRETBODY: %q", got)
	}
	if strings.Contains(got, "s3cret") {
		t.Errorf("err leaks base-URL userinfo s3cret: %q", got)
	}
	if !strings.Contains(got, "status=400") {
		t.Errorf("err lacks status=400 (error swallowed?): %q", got)
	}
	if !strings.Contains(got, "request_id=req_x") {
		t.Errorf("err lacks request_id=req_x: %q", got)
	}
}
