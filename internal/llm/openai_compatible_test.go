package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// makeOAICompatResponse wraps content in the choices[0].message envelope.
func makeOAICompatResponse(content string) string {
	resp := map[string]any{
		"choices": []map[string]any{
			{"message": map[string]string{"content": content}},
		},
	}
	b, _ := json.Marshal(resp)
	return string(b)
}

// newTestOAICompatClient builds an OpenAICompatibleClient pointing at the given
// httptest.Server URL, bypassing URL validation for localhost test servers.
func newTestOAICompatClient(t *testing.T, srvURL, model, apiKey string) *OpenAICompatibleClient {
	t.Helper()
	return &OpenAICompatibleClient{
		apiKey:   apiKey,
		model:    model,
		http:     &http.Client{Timeout: openAICompatibleTimeout},
		endpoint: srvURL + "/v1/chat/completions",
	}
}

// TestOpenAICompatible_EmptyBaseURL verifies the "missing config, skip" sentinel:
// empty BaseURL returns (nil, nil) without error.
func TestOpenAICompatible_EmptyBaseURL(t *testing.T) {
	c, err := NewOpenAICompatibleClient(OpenAICompatibleConfig{
		BaseURL: "",
		Model:   "llama3.2",
		APIKey:  "key",
	})
	if err != nil {
		t.Errorf("expected nil error for empty BaseURL, got: %v", err)
	}
	if c != nil {
		t.Errorf("expected nil client for empty BaseURL, got non-nil")
	}
}

// TestOpenAICompatible_BlockedIPLiteral verifies that a cloud-metadata IP
// (169.254.169.254) is rejected at construction time.
func TestOpenAICompatible_BlockedIPLiteral(t *testing.T) {
	c, err := NewOpenAICompatibleClient(OpenAICompatibleConfig{
		BaseURL: "http://169.254.169.254/",
		Model:   "llama3.2",
		APIKey:  "key",
	})
	if err == nil {
		t.Fatal("expected error for link-local metadata IP, got nil")
	}
	if c != nil {
		t.Errorf("expected nil client on error, got non-nil")
	}
	if errMsg := err.Error(); errMsg == "" {
		t.Error("error message is empty")
	}
	// Ensure the word "blocked" appears so acceptance criteria #3 passes.
	if !strings.Contains(err.Error(), "blocked") {
		t.Errorf("error %q does not contain 'blocked'", err.Error())
	}
}

// TestOpenAICompatible_BlockedPrivateIP verifies that 192.168.x.x is NOT
// blocked at constructor time (only at SafeDial time) so that Ollama on a LAN
// can be configured without failing at startup.
// If the security tradeoff changes this test documents the expected behaviour.
func TestOpenAICompatible_BlockedPrivateIP(t *testing.T) {
	// 192.168.1.1 is RFC-1918 but NOT in the constructor-blocked ranges.
	// Constructor should succeed; SafeDial would block at connect time.
	c, err := NewOpenAICompatibleClient(OpenAICompatibleConfig{
		BaseURL: "http://192.168.1.1/",
		Model:   "llama3.2",
		APIKey:  "key",
	})
	// Constructor should succeed (private LAN is allowed at construction time).
	if err != nil {
		t.Errorf("unexpected error for private LAN IP at constructor time: %v", err)
	}
	if c == nil {
		t.Error("expected non-nil client for private LAN IP at constructor time")
	}
}

// TestOpenAICompatible_BearerAuthHeader verifies the API key is sent only via
// Authorization header (never in URL query).
func TestOpenAICompatible_BearerAuthHeader(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		// API key must NOT be in URL query string.
		if r.URL.RawQuery != "" {
			t.Errorf("URL has query string %q — API keys must be in headers only", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(makeOAICompatResponse("hello")))
	}))
	defer srv.Close()

	c := newTestOAICompatClient(t, srv.URL, "llama3.2", "test-key-abc")
	_, err := c.CompleteJSON(context.Background(), JSONRequest{
		Task: "test", System: "sys", User: "user", MaxTokens: 100,
	})
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if gotAuth != "Bearer test-key-abc" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "Bearer test-key-abc")
	}
}

// TestOpenAICompatible_Success verifies a happy-path response is parsed correctly.
func TestOpenAICompatible_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(makeOAICompatResponse("hello")))
	}))
	defer srv.Close()

	c := newTestOAICompatClient(t, srv.URL, "llama3.2", "key")
	out, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	if err != nil {
		t.Fatalf("CompleteJSON: %v", err)
	}
	if out != "hello" {
		t.Errorf("out = %q, want %q", out, "hello")
	}
}

// TestOpenAICompatible_429Retryable verifies that a 429 response produces a *Retryable.
func TestOpenAICompatible_429Retryable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	defer srv.Close()

	c := newTestOAICompatClient(t, srv.URL, "llama3.2", "key")
	_, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	if err == nil {
		t.Fatal("expected error for 429, got nil")
	}
	var retry *Retryable
	if !errors.As(err, &retry) {
		t.Fatalf("err type = %T, want *Retryable", err)
	}
	if retry.Reason != reasonHTTP429 {
		t.Errorf("reason = %q, want %q", retry.Reason, reasonHTTP429)
	}
}

// TestOpenAICompatible_EmptyChoices verifies that an empty choices array
// produces a *Retryable so the chain falls through.
func TestOpenAICompatible_EmptyChoices(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer srv.Close()

	c := newTestOAICompatClient(t, srv.URL, "llama3.2", "key")
	_, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"})
	if err == nil {
		t.Fatal("expected error for empty choices, got nil")
	}
	var retry *Retryable
	if !errors.As(err, &retry) {
		t.Fatalf("err type = %T, want *Retryable", err)
	}
	if retry.Reason != reasonEmptyContent {
		t.Errorf("reason = %q, want %q", retry.Reason, reasonEmptyContent)
	}
}

// TestF1207_08_OpenAICompatibleParsesUsage: usage block parsed; absent -> 0.
// [F1207-08]
func TestF1207_08_OpenAICompatibleParsesUsage(t *testing.T) {
	tests := []struct {
		name         string
		body         string
		wantIn, want int
	}{
		{"usage present", `{"choices":[{"message":{"content":"{}"}}],"usage":{"prompt_tokens":11,"completion_tokens":7}}`, 11, 7},
		{"usage absent", makeOAICompatResponse("{}"), 0, 0},
		{"usage present but content empty", `{"choices":[{"message":{"content":"  "}}],"usage":{"prompt_tokens":4,"completion_tokens":2}}`, 4, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := newTestOAICompatClient(t, srv.URL, "m", "")
			_, u, err := c.CompleteJSONUsage(context.Background(), JSONRequest{Task: "t"})
			if tc.name == "usage present but content empty" {
				if err == nil {
					t.Fatal("expected empty-content error")
				}
			} else if err != nil {
				t.Fatalf("CompleteJSONUsage: %v", err)
			}
			if u.InputTokens != tc.wantIn || u.OutputTokens != tc.want {
				t.Errorf("usage = %+v, want in %d out %d", u, tc.wantIn, tc.want)
			}
		})
	}
}

// [SE221-09] TestOpenAICompatible_SE221_09_UserinfoNotInTransportError builds
// through the public constructor and fails at the transport; neither the error
// text nor the endpoint may carry the BASE_URL userinfo.
func TestOpenAICompatible_SE221_09_UserinfoNotInTransportError(t *testing.T) {
	for _, tc := range []struct{ name, baseURL string }{
		{"token-as-user", "http://TOKENSENTINEL9@127.0.0.1:1"},
		{"user-pass", "http://u:PWSENTINEL9@127.0.0.1:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewOpenAICompatibleClient(OpenAICompatibleConfig{BaseURL: tc.baseURL, Model: "m"})
			if err != nil || c == nil {
				t.Fatalf("construct: c=%v err=%v", c, err)
			}
			if strings.Contains(c.endpoint, "SENTINEL9") {
				t.Errorf("endpoint carries userinfo: %q", c.endpoint)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err = c.CompleteJSON(ctx, JSONRequest{Task: "t"})
			if err == nil {
				t.Fatal("expected a transport error")
			}
			if strings.Contains(err.Error(), "SENTINEL9") {
				t.Errorf("error text carries userinfo: %q", err.Error())
			}
		})
	}
}

// [SE221-09] TestOpenAICompatible_SE221_09_BasicAuthFromUserinfo pins that the
// userinfo still reaches the server as the Basic header net/http used to derive,
// and that an APIKey keeps priority.
func TestOpenAICompatible_SE221_09_BasicAuthFromUserinfo(t *testing.T) {
	basic := func(s string) string { return "Basic " + base64.StdEncoding.EncodeToString([]byte(s)) }
	for _, tc := range []struct{ name, userinfo, apiKey, want string }{
		{"token-as-user", "TOKENSENTINEL9@", "", basic("TOKENSENTINEL9:")},
		{"user-pass", "u:pw@", "", basic("u:pw")},
		{"apikey-wins", "u:pw@", "k", "Bearer k"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotAuth string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAuth = r.Header.Get("Authorization")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(makeOAICompatResponse("hello")))
			}))
			defer srv.Close()
			c, err := NewOpenAICompatibleClient(OpenAICompatibleConfig{
				BaseURL: "http://" + tc.userinfo + srv.Listener.Addr().String(), Model: "m", APIKey: tc.apiKey,
			})
			if err != nil || c == nil {
				t.Fatalf("construct: c=%v err=%v", c, err)
			}
			c.http = &http.Client{Timeout: openAICompatibleTimeout}
			if _, err := c.CompleteJSON(context.Background(), JSONRequest{Task: "t"}); err != nil {
				t.Fatalf("CompleteJSON: %v", err)
			}
			if gotAuth != tc.want {
				t.Errorf("Authorization = %q, want %q", gotAuth, tc.want)
			}
		})
	}
}

// [SE221-09] TestOpenAICompatible_SE221_09_NoUserinfoEndpointUnchanged pins that
// a BASE_URL without userinfo keeps the byte-for-byte pre-fix endpoint.
func TestOpenAICompatible_SE221_09_NoUserinfoEndpointUnchanged(t *testing.T) {
	for _, baseURL := range []string{"http://localhost:11434/", "http://10.0.0.5:8000/proxy", "HTTP://localhost:11434"} {
		c, err := NewOpenAICompatibleClient(OpenAICompatibleConfig{BaseURL: baseURL, Model: "m"})
		if err != nil || c == nil {
			t.Fatalf("%q: c=%v err=%v", baseURL, c, err)
		}
		if want := strings.TrimRight(baseURL, "/") + "/v1/chat/completions"; c.endpoint != want {
			t.Errorf("%q: endpoint = %q, want %q", baseURL, c.endpoint, want)
		}
	}
}

// [F221-11] TestOpenAICompatible_SE221_11_HostlessBaseURL pins that BASE_URL
// shapes which parse cleanly but carry no host are refused at construction
// with the fixed error, and the credential never appears in it.
func TestOpenAICompatible_SE221_11_HostlessBaseURL(t *testing.T) {
	const want = "openai-compatible: BASE_URL must be an http:// or https:// URL"
	for _, tc := range []struct{ name, baseURL string }{
		{"opaque", "https:TOKENSENTINEL9@gw.example"},
		{"one_slash", "https:/TOKENSENTINEL9@gw.example"},
		{"three_slash", "https:///TOKENSENTINEL9@gw.example"},
		{"user_pass", "https:u:PWSENTINEL9@gw.example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewOpenAICompatibleClient(OpenAICompatibleConfig{BaseURL: tc.baseURL, Model: "m"})
			if err == nil {
				t.Fatalf("want a config error, got client %v", c)
			}
			if err.Error() != want {
				t.Errorf("error = %q, want %q", err.Error(), want)
			}
			if c != nil {
				t.Errorf("client = %v, want nil", c)
			}
			if strings.Contains(err.Error(), "SENTINEL9") {
				t.Errorf("error echoes the secret: %q", err.Error())
			}
		})
	}
}

// [F222-01] TestOpenAICompatible_SE222_01_AtWithoutUserinfo pins that an "@"
// url.Parse did not take as userinfo (credential with an unencoded / ? or #)
// is refused with the fixed error, while ordinary shapes still build.
func TestOpenAICompatible_SE222_01_AtWithoutUserinfo(t *testing.T) {
	const want = "openai-compatible: BASE_URL must be an http:// or https:// URL"
	for _, tc := range []struct {
		name, baseURL string
		reject        bool
	}{
		{"slash_in_user_token", "https://TOKENSENTINEL9/x@gw.example", true},
		{"port_digits_then_slash", "https://u:1234/PWSENTINEL9@gw.example", true},
		{"query_at", "https://gw.example/v1?k=TOKENSENTINEL9@x", true},
		{"fragment_at", "https://gw.example/v1#TOKENSENTINEL9@x", true},
		{"userinfo_parsed", "https://u:pw@gw.example", false},
		{"no_at", "https://gw.example/v1", false},
		// [F222-05] userinfo parsed, but an unencoded "@" in the password spills
		// into path / query: reject. "@" inside the password with nothing after
		// it to split on parses cleanly: accept.
		{"pw_at_then_slash", "https://u:p@h/PWSENTINEL9@gw.example", true},
		{"pw_at_then_query", "https://u:p@h?PWSENTINEL9@gw.example", true},
		{"pw_at_parsed", "https://u:p@ss@gw.example", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewOpenAICompatibleClient(OpenAICompatibleConfig{BaseURL: tc.baseURL, Model: "m"})
			if !tc.reject {
				if err != nil || c == nil {
					t.Fatalf("want a client, got c=%v err=%v", c, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("want a config error, got client %v", c)
			}
			if err.Error() != want {
				t.Errorf("error = %q, want %q", err.Error(), want)
			}
			if c != nil {
				t.Errorf("client = %v, want nil", c)
			}
			if strings.Contains(err.Error(), "SENTINEL9") {
				t.Errorf("error echoes the secret: %q", err.Error())
			}
		})
	}
}

// [F221-10] TestOpenAICompatible_SE221_10_RedirectAuth calls the CheckRedirect of the client the
// public constructor built (the one net/http invokes while following a
// redirect) and asserts what happens to Authorization on the next hop.
// CheckRedirect's own return value is ignored: IsSafeURL may need DNS, and
// the header strip runs before it.
func TestOpenAICompatible_SE221_10_RedirectAuth(t *testing.T) {
	const basic = "Basic dTpwdw=="
	for _, tc := range []struct {
		name, baseURL, apiKey, target, nextAuth, want string
	}{
		{"port_change", "https://u:pw@93.184.216.34:8443", "", "https://93.184.216.34:9443/x", basic, ""},
		{"https_to_http_downgrade", "https://u:pw@93.184.216.34", "", "http://93.184.216.34/x", basic, ""},
		{"subdomain", "https://u:pw@gw.test", "", "https://evil.gw.test/x", basic, ""},
		{"same_origin_keeps_basic", "https://u:pw@93.184.216.34:8443", "", "https://93.184.216.34:8443/other/path", basic, basic},
		// [F1224-112] the Bearer key follows same-origin hops only, with or
		// without userinfo in BASE_URL.
		{"api_key_port_change", "https://u:pw@93.184.216.34:8443", "k", "https://93.184.216.34:9443/x", "Bearer k", ""},
		{"no_userinfo_cross_port", "https://93.184.216.34:8443", "", "https://93.184.216.34:9443/x", "Bearer k", ""},
		{"api_key_https_to_http_downgrade", "https://93.184.216.34", "k", "http://93.184.216.34/x", "Bearer k", ""},
		{"api_key_subdomain", "https://gw.test", "k", "https://evil.gw.test/x", "Bearer k", ""},
		{"api_key_http_to_https", "http://93.184.216.34", "k", "https://93.184.216.34/x", "Bearer k", ""},
		{"api_key_same_origin", "https://93.184.216.34:8443", "k", "https://93.184.216.34:8443/other/path", "Bearer k", "Bearer k"},
		{"api_key_no_userinfo_port_change", "https://93.184.216.34:8443", "k", "https://93.184.216.34:9443/x", "Bearer k", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewOpenAICompatibleClient(OpenAICompatibleConfig{BaseURL: tc.baseURL, Model: "m", APIKey: tc.apiKey})
			if err != nil || c == nil {
				t.Fatalf("construct: c=%v err=%v", c, err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			first, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, nil)
			if err != nil {
				t.Fatalf("first request: %v", err)
			}
			next, err := http.NewRequestWithContext(ctx, http.MethodPost, tc.target, nil)
			if err != nil {
				t.Fatalf("next request: %v", err)
			}
			// net/http copies the first request's headers onto the redirect
			// request before it calls CheckRedirect; mimic that by hand.
			next.Header.Set("Authorization", tc.nextAuth)
			_ = c.http.CheckRedirect(next, []*http.Request{first})
			if got := next.Header.Get("Authorization"); got != tc.want {
				t.Errorf("Authorization on next hop = %q, want %q", got, tc.want)
			}
		})
	}
}
