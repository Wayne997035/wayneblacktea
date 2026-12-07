package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"
)

// newTestClient constructs a Client that points at the given URL directly,
// bypassing the DISCORD_WEBHOOK_URL env lookup done by NewClient.
func newTestClient(webhookURL string) *Client {
	return &Client{
		webhookURL: webhookURL,
		http:       &http.Client{},
	}
}

// TestClient_Send_success verifies that Send returns no error when the server
// responds with 204 No Content (the canonical Discord webhook success code).
func TestClient_Send_success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	c := newTestClient(srv.URL)
	if err := c.Send(context.Background(), "hello world"); err != nil {
		t.Fatalf("Send returned unexpected error: %v", err)
	}
}

// TestClient_Send_serverError verifies that Send returns an error whose message
// contains "status 500" when the server responds with 500.
func TestClient_Send_serverError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := newTestClient(srv.URL)
	err := c.Send(context.Background(), "trigger server error")
	if err == nil {
		t.Fatal("expected error for 500 response, got nil")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("error message should contain status code 500, got: %v", err)
	}
}

// TestClient_SendEmbed_success verifies that SendEmbed sends a JSON payload
// that contains the embed fields and returns no error on a 200 response.
func TestClient_SendEmbed_success(t *testing.T) {
	var receivedBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		receivedBody, err = io.ReadAll(io.LimitReader(r.Body, 4096))
		if err != nil {
			http.Error(w, "read error", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := newTestClient(srv.URL)
	const title = "Test Embed Title"
	const description = "Test embed description"
	const color = "0x00FF00"

	if err := c.SendEmbed(context.Background(), title, description, color); err != nil {
		t.Fatalf("SendEmbed returned unexpected error: %v", err)
	}

	// Parse the received payload and verify embed fields.
	var payload webhookPayload
	if err := json.Unmarshal(receivedBody, &payload); err != nil {
		t.Fatalf("failed to parse sent payload: %v — body: %q", err, receivedBody)
	}
	if len(payload.Embeds) != 1 {
		t.Fatalf("expected 1 embed in payload, got %d", len(payload.Embeds))
	}
	embed := payload.Embeds[0]
	if embed.Title != title {
		t.Errorf("embed.Title = %q, want %q", embed.Title, title)
	}
	if embed.Description != description {
		t.Errorf("embed.Description = %q, want %q", embed.Description, description)
	}
	// 0x00FF00 = 65280 decimal.
	const wantColor = 65280
	if embed.Color != wantColor {
		t.Errorf("embed.Color = %d, want %d", embed.Color, wantColor)
	}
}

// TestClient_SendEmbed_invalidColor verifies that SendEmbed defaults to color=0
// when given an unparseable hex color string and still returns no error on success.
func TestClient_SendEmbed_invalidColor(t *testing.T) {
	var receivedBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		receivedBody, err = io.ReadAll(io.LimitReader(r.Body, 4096))
		if err != nil {
			http.Error(w, "read error", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := newTestClient(srv.URL)
	if err := c.SendEmbed(context.Background(), "title", "desc", "not-a-color"); err != nil {
		t.Fatalf("SendEmbed returned unexpected error: %v", err)
	}

	var payload webhookPayload
	if err := json.Unmarshal(receivedBody, &payload); err != nil {
		t.Fatalf("failed to parse sent payload: %v", err)
	}
	if len(payload.Embeds) != 1 {
		t.Fatalf("expected 1 embed, got %d", len(payload.Embeds))
	}
	if payload.Embeds[0].Color != 0 {
		t.Errorf("expected color=0 for invalid hex, got %d", payload.Embeds[0].Color)
	}
}

// TestClient_Send_non2xx verifies that any non-2xx status (e.g. 400) is treated
// as an error.
func TestClient_Send_non2xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	c := newTestClient(srv.URL)
	err := c.Send(context.Background(), "bad request trigger")
	if err == nil {
		t.Fatal("expected error for 400 response, got nil")
	}
	if !strings.Contains(err.Error(), "400") {
		t.Errorf("error message should contain 400, got: %v", err)
	}
}

// TestClient_Send_contentTypeJSON verifies that the outgoing POST request
// carries Content-Type: application/json (required by Discord's API).
func TestClient_Send_contentTypeJSON(t *testing.T) {
	var gotContentType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotContentType = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	c := newTestClient(srv.URL)
	if err := c.Send(context.Background(), "check headers"); err != nil {
		t.Fatalf("Send returned unexpected error: %v", err)
	}
	if !strings.HasPrefix(gotContentType, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", gotContentType)
	}
}

// TestNewClient_MissingEnv verifies that NewClient returns nil when
// DISCORD_WEBHOOK_URL is not set (graceful degradation documented in the source).
func TestNewClient_MissingEnv(t *testing.T) {
	// This test relies on DISCORD_WEBHOOK_URL being unset in the test
	// environment (standard CI / local dev without a Discord webhook).
	// If the env is set the test is inconclusive — skip it.
	t.Setenv("DISCORD_WEBHOOK_URL", "")

	c := NewClient()
	if c != nil {
		t.Errorf("NewClient with empty env should return nil, got %+v", c)
	}
}

// TestNewClient_WithEnv verifies that NewClient returns a non-nil Client
// when DISCORD_WEBHOOK_URL is set.
func TestNewClient_WithEnv(t *testing.T) {
	t.Setenv("DISCORD_WEBHOOK_URL", "https://discord.com/api/webhooks/fake/url")

	c := NewClient()
	if c == nil {
		t.Error("NewClient should return non-nil Client when env is set")
	}
}

// TestClient_NilReceiver_ReturnsErrClientNotConfigured pins the
// receiver-level guard in post (security review PR #157 m-2): a nil
// *Client — however it reaches Send/SendEmbed, not just via the single
// wireDiscordSender call site in cmd/server/main.go:952 — must return
// ErrClientNotConfigured, not panic. Mirrors
// internal/notion.TestUpsertDailyPage's nil-receiver case.
func TestClient_NilReceiver_ReturnsErrClientNotConfigured(t *testing.T) {
	var c *Client // deliberately nil, not NewClient()

	if err := c.Send(context.Background(), "hello"); !errors.Is(err, ErrClientNotConfigured) {
		t.Errorf("Send on nil receiver: err = %v, want ErrClientNotConfigured", err)
	}
	if err := c.SendEmbed(context.Background(), "t", "d", "0x00FF00"); !errors.Is(err, ErrClientNotConfigured) {
		t.Errorf("SendEmbed on nil receiver: err = %v, want ErrClientNotConfigured", err)
	}
}

// closedServerURL returns the base URL of a server that has been shut down, so
// connecting to it is refused.
func closedServerURL(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	base := srv.URL
	srv.Close()
	return base
}

const (
	f66Token = "SECRETTOKENabc"
	f66ID    = "123456"
)

func assertNoWebhookSecret(t *testing.T, err error) {
	t.Helper()
	for _, s := range []string{f66Token, f66ID} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("error leaks %q: %q", s, err.Error())
		}
	}
}

// [F1207-66] TestClient_F1207_66_TransportErrorOmitsWebhookURL: errors returned
// by Send carry no webhook id or token, and errors.Is keeps the original
// identity.
func TestClient_F1207_66_TransportErrorOmitsWebhookURL(t *testing.T) {
	base := closedServerURL(t)
	hook := base + "/api/webhooks/" + f66ID + "/" + f66Token

	t.Run("control", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodPost, hook, bytes.NewReader([]byte("{}")))
		if err != nil {
			t.Fatal(err)
		}
		_, derr := (&http.Client{}).Do(req)
		if derr == nil {
			t.Fatal("control: Do succeeded against a closed server")
		}
		for _, s := range []string{f66Token, f66ID} {
			if !strings.Contains(derr.Error(), s) {
				t.Fatalf("control: raw error lacks %q, test would be vacuous: %q", s, derr.Error())
			}
		}
	})

	var errs = map[string]error{}

	t.Run("deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
		defer cancel()
		time.Sleep(time.Millisecond)
		err := newTestClient(hook).Send(ctx, "x")
		if err == nil {
			t.Fatal("want error")
		}
		errs["deadline"] = err
		if want := "sending discord webhook: Post: context deadline exceeded"; err.Error() != want {
			t.Errorf("Error() = %q, want %q", err.Error(), want)
		}
		assertNoWebhookSecret(t, err)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Error("errors.Is(DeadlineExceeded) = false")
		}
	})

	t.Run("refused", func(t *testing.T) {
		err := newTestClient(hook).Send(context.Background(), "x")
		if err == nil {
			t.Fatal("want error")
		}
		errs["refused"] = err
		if !strings.HasPrefix(err.Error(), "sending discord webhook: Post: dial tcp 127.0.0.1:") ||
			!strings.HasSuffix(err.Error(), "connection refused") {
			t.Errorf("Error() = %q", err.Error())
		}
		assertNoWebhookSecret(t, err)
		if !errors.Is(err, syscall.ECONNREFUSED) {
			t.Error("errors.Is(ECONNREFUSED) = false")
		}
	})

	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := newTestClient(hook).Send(ctx, "x")
		if err == nil {
			t.Fatal("want error")
		}
		assertNoWebhookSecret(t, err)
		if !errors.Is(err, context.Canceled) {
			t.Error("errors.Is(Canceled) = false")
		}
	})

	t.Run("bad request URL", func(t *testing.T) {
		bad := "http://x/api/webhooks/1/" + f66Token + "\x7f"
		if _, rerr := http.NewRequest(http.MethodPost, bad, nil); rerr == nil || !strings.Contains(rerr.Error(), f66Token) {
			t.Fatalf("control: raw request error must carry the token, got %v", rerr)
		}
		err := newTestClient(bad).Send(context.Background(), "x")
		if err == nil {
			t.Fatal("want error")
		}
		errs["bad"] = err
		if want := "creating discord request: parse: net/url: invalid control character in URL"; err.Error() != want {
			t.Errorf("Error() = %q, want %q", err.Error(), want)
		}
		if strings.Contains(err.Error(), f66Token) {
			t.Errorf("error leaks the token: %q", err.Error())
		}
	})

	t.Run("no raw error reachable", func(t *testing.T) {
		if len(errs) != 3 {
			t.Fatalf("collected %d errors, want 3 (earlier subtests failed?)", len(errs))
		}
		for name, err := range errs {
			var ue *url.Error
			if errors.As(err, &ue) {
				t.Errorf("%s: errors.As recovered *url.Error with URL %q", name, ue.URL)
			}
		}
	})
}

// [F1207-66] TestClient_F1207_66_OtherErrorPathsCarryNoURL pins the paths that
// were checked and need no fix: non-2xx status and a body cut mid-stream.
func TestClient_F1207_66_OtherErrorPathsCarryNoURL(t *testing.T) {
	t.Run("status 500", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		err := newTestClient(srv.URL+"/api/webhooks/"+f66ID+"/"+f66Token).Send(context.Background(), "x")
		if err == nil || err.Error() != "discord webhook returned status 500" {
			t.Fatalf("err = %v", err)
		}
		assertNoWebhookSecret(t, err)
	})
	t.Run("body cut mid-stream", func(t *testing.T) {
		ln, lerr := net.Listen("tcp", "127.0.0.1:0")
		if lerr != nil {
			t.Fatal(lerr)
		}
		defer ln.Close()
		go func() {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			buf := make([]byte, 4096)
			_, _ = conn.Read(buf)
			_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nabcde"))
		}()
		err := newTestClient("http://"+ln.Addr().String()+"/api/webhooks/"+f66ID+"/"+f66Token).Send(context.Background(), "x")
		if err == nil || err.Error() != "draining discord response: unexpected EOF" {
			t.Fatalf("err = %v, want draining discord response: unexpected EOF", err)
		}
		assertNoWebhookSecret(t, err)
	})
}
