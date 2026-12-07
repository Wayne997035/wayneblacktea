package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// probeTestBearer is the Authorization value a client built with the key
// "test-key" must send.
const probeTestBearer = "Bearer " + "test-key"

// probeChain builds a chain around a GroqClient pointed at srvURL with the
// given model, plus a recording notifier.
func probeChain(t *testing.T, srvURL, model string) (*Chain, *recNotifier) {
	t.Helper()
	g, err := NewGroqClient(GroqConfig{APIKey: "test-key", Model: model})
	if err != nil {
		t.Fatalf("NewGroqClient: %v", err)
	}
	g.setEndpoint(srvURL + "/chat/completions")
	n := newRecNotifier()
	c := NewChain(g)
	c.SetNotifier(n)
	return c, n
}

func modelsServer(status int, body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
}

func TestGroqProbe_ModelNotListedNotifies(t *testing.T) {
	// [F1203-53]
	buf := captureLogs(t)
	srv := modelsServer(http.StatusOK, `{"data":[{"id":"other-model"}]}`)
	defer srv.Close()
	c, n := probeChain(t, srv.URL, "gone-model")
	c.ProbeGroqModels(context.Background())
	ev := n.expect(t, 1)[0]
	if ev.Kind != EventModelNotListed || ev.Reason != "model_not_listed" || ev.Model != "gone-model" || ev.Provider != provGroq {
		t.Errorf("event = %+v", ev)
	}
	if !strings.Contains(buf.String(), "level=ERROR") {
		t.Errorf("no ERROR line; log:\n%s", buf.String())
	}
}

func TestGroqProbe_ModelListedLogsInfoOnly(t *testing.T) {
	// [F1203-53]
	buf := captureLogs(t)
	srv := modelsServer(http.StatusOK, `{"data":[{"id":"other"},{"id":"good-model"}]}`)
	defer srv.Close()
	c, n := probeChain(t, srv.URL, "good-model")
	c.ProbeGroqModels(context.Background())
	n.expect(t, 0)
	if !strings.Contains(buf.String(), "level=INFO") || strings.Contains(buf.String(), "level=ERROR") {
		t.Errorf("want INFO and no ERROR; log:\n%s", buf.String())
	}
}

func TestGroqProbe_InconclusiveResponsesWarnOnly(t *testing.T) {
	// [F1203-53]
	tests := []struct {
		name   string
		status int
		body   string
		closed bool
	}{
		{"429", http.StatusTooManyRequests, `{}`, false},
		{"401", http.StatusUnauthorized, `{}`, false},
		{"500", http.StatusInternalServerError, `{}`, false},
		{"connection refused", 0, "", true},
		{"200 but not JSON", http.StatusOK, `<html>nope</html>`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			buf := captureLogs(t)
			srv := modelsServer(tt.status, tt.body)
			if tt.closed {
				srv.Close()
			} else {
				defer srv.Close()
			}
			c, n := probeChain(t, srv.URL, "any-model")
			c.ProbeGroqModels(context.Background())
			n.expect(t, 0)
			log := buf.String()
			if !strings.Contains(log, "level=WARN") {
				t.Errorf("want a WARN; log:\n%s", log)
			}
			if strings.Contains(log, "level=ERROR") {
				t.Errorf("inconclusive probe must not log ERROR; log:\n%s", log)
			}
		})
	}
}

func TestGroqProbe_RequestsModelsWithBearer(t *testing.T) {
	// [F1203-53]
	buf := captureLogs(t)
	var gotPath, gotMethod, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod, gotAuth = r.URL.Path, r.Method, r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	}))
	defer srv.Close()
	c, _ := probeChain(t, srv.URL, "m")
	c.ProbeGroqModels(context.Background())
	if !strings.HasSuffix(gotPath, "/models") || gotMethod != http.MethodGet {
		t.Errorf("request = %s %s, want GET .../models", gotMethod, gotPath)
	}
	if gotAuth != probeTestBearer {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if strings.Contains(buf.String(), "test-key") {
		t.Errorf("log leaks the API key:\n%s", buf.String())
	}
}

func TestChain_ProbeGroqModelsSkipsWithoutGroqProvider(t *testing.T) {
	// [F1203-53]
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	n := newRecNotifier()
	c := NewChain(&stubClient{name: "other", out: "ok"})
	c.SetNotifier(n)
	c.ProbeGroqModels(context.Background())
	n.expect(t, 0)
	if hits.Load() != 0 {
		t.Errorf("requests = %d, want 0", hits.Load())
	}
}

// TestProbe_F1207_47_WarnRedacted: a transport error whose text carries a
// Google-style key in the URL query reaches the probe WARN redacted.
func TestProbe_F1207_47_WarnRedacted(t *testing.T) {
	const key = "AIzaSyAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	srv := modelsServer(http.StatusOK, `{"data":[]}`)
	dead := srv.URL
	srv.Close() // connection refused on the next dial

	buf := captureLogs(t)
	g, err := NewGroqClient(GroqConfig{APIKey: "test-key", Model: "m"})
	if err != nil {
		t.Fatalf("NewGroqClient: %v", err)
	}
	g.setEndpoint(dead + "/x?key=" + key + "/chat/completions")
	c := NewChain(g)
	c.ProbeGroqModels(context.Background())

	got := buf.String()
	if !strings.Contains(got, "probe inconclusive") {
		t.Fatalf("no probe WARN; log:\n%s", got)
	}
	if !strings.Contains(got, "key=[REDACTED]") {
		t.Errorf("WARN lacks key=[REDACTED]; log:\n%s", got)
	}
	if strings.Contains(got, "AIza") {
		t.Errorf("WARN leaks the key; log:\n%s", got)
	}
}
