package search

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// makeOpenAIEmbedResponse builds a /v1/embeddings response JSON.
func makeOpenAIEmbedResponse(embedding []float32) string {
	resp := map[string]any{
		"data": []map[string]any{
			{"embedding": embedding},
		},
	}
	b, _ := json.Marshal(resp)
	return string(b)
}

// newTestEmbedding builds an OpenAICompatibleEmbeddingClient pointing at
// the given httptest.Server URL, bypassing URL validation for test servers.
func newTestEmbedding(srvURL, model, apiKey string) *OpenAICompatibleEmbeddingClient {
	return &OpenAICompatibleEmbeddingClient{
		apiKey:   apiKey,
		model:    model,
		endpoint: srvURL + "/v1/embeddings",
		http:     &http.Client{Timeout: openAIEmbedTimeout},
	}
}

// TestOpenAIEmbed_EmptyBaseURL verifies (nil, nil) is returned for empty URL.
func TestOpenAIEmbed_EmptyBaseURL(t *testing.T) {
	c, err := NewOpenAICompatibleEmbeddingClient("", "model", "key")
	if err != nil {
		t.Errorf("expected nil error for empty BaseURL, got: %v", err)
	}
	if c != nil {
		t.Errorf("expected nil client for empty BaseURL, got non-nil")
	}
}

// TestOpenAIEmbed_BlockedIPLiteral verifies that 169.254.169.254 (cloud
// metadata) is rejected at construction time with an error.
func TestOpenAIEmbed_BlockedIPLiteral(t *testing.T) {
	c, err := NewOpenAICompatibleEmbeddingClient("http://169.254.169.254/", "model", "")
	if err == nil {
		t.Fatal("expected error for link-local metadata IP, got nil")
	}
	if c != nil {
		t.Errorf("expected nil client on SSRF error, got non-nil")
	}
	if !strings.Contains(err.Error(), "blocked") {
		t.Errorf("error %q does not contain 'blocked'", err.Error())
	}
}

// TestOpenAIEmbed_BearerAuthHeader verifies the API key is sent only via
// Authorization header (never in URL query).
func TestOpenAIEmbed_BearerAuthHeader(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.RawQuery != "" {
			t.Errorf("URL has query string %q — API keys must be in headers only", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(makeOpenAIEmbedResponse([]float32{0.1, 0.2, 0.3})))
	}))
	defer srv.Close()

	c := newTestEmbedding(srv.URL, "nomic-embed-text", "secret-key")
	_, err := c.Embed(context.Background(), "hello world")
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if gotAuth != "Bearer secret-key" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "Bearer secret-key")
	}
}

// TestOpenAIEmbed_Success verifies the happy-path float32 slice is returned.
func TestOpenAIEmbed_Success(t *testing.T) {
	wantVec := []float32{0.1, 0.2, 0.3}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(makeOpenAIEmbedResponse(wantVec)))
	}))
	defer srv.Close()

	c := newTestEmbedding(srv.URL, "model", "key")
	got, err := c.Embed(context.Background(), "some text")
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(got) != len(wantVec) {
		t.Fatalf("len(got) = %d, want %d", len(got), len(wantVec))
	}
	for i, v := range got {
		if v != wantVec[i] {
			t.Errorf("got[%d] = %f, want %f", i, v, wantVec[i])
		}
	}
}

// TestOpenAIEmbed_NonOK_BodyRedacted verifies that a non-OK response body with
// a Bearer token does NOT expose the raw token in the error message.
// Uses a JWT-style Bearer token (eyJ...) which matches credentialRe's
// `Bearer\s+ey[A-Za-z0-9._-]+` pattern.
func TestOpenAIEmbed_NonOK_BodyRedacted(t *testing.T) {
	// rawToken is a fake JWT used solely to test redaction; it is NOT a real
	// credential. Declared as a var (not const) to avoid gosec G101 false-positive.
	rawToken := "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.secret" //nolint:gosec // reason: test-only fake token, not a real credential
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"auth failed","detail":"Bearer ` + rawToken + ` is invalid"}`))
	}))
	defer srv.Close()

	c := newTestEmbedding(srv.URL, "model", "key")
	_, err := c.Embed(context.Background(), "text")
	if err == nil {
		t.Fatal("expected error for 503, got nil")
	}
	errMsg := err.Error()
	if strings.Contains(errMsg, rawToken) {
		t.Errorf("error message leaks raw token: %q", errMsg)
	}
	if !strings.Contains(errMsg, "503") {
		t.Errorf("error message missing status code: %q", errMsg)
	}
}

// TestOpenAIEmbed_CredentialScrubbed verifies that credential patterns in the
// input text are scrubbed before being sent to the upstream endpoint.
func TestOpenAIEmbed_CredentialScrubbed(t *testing.T) {
	var capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		capturedBody = string(buf[:n])
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(makeOpenAIEmbedResponse([]float32{0.5})))
	}))
	defer srv.Close()

	c := newTestEmbedding(srv.URL, "model", "key")
	sensitiveText := "user said: password=secret123 is the key"
	_, err := c.Embed(context.Background(), sensitiveText)
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if strings.Contains(capturedBody, "secret123") {
		t.Errorf("upstream request contains unredacted credential: %q", capturedBody)
	}
	if !strings.Contains(capturedBody, "[REDACTED]") {
		t.Errorf("upstream request missing [REDACTED] placeholder: %q", capturedBody)
	}
}

// [SE221-01] The constructor error never echoes any part of BASE_URL.
func TestNewOpenAICompatibleEmbeddingClient_SE221_01_NoEcho(t *testing.T) {
	cases := []struct{ name, url string }{
		{"a_slash_in_password", "https://u:PWSENTINEL9/x@public-api.test/"},
		{"b_space_in_password", "https://u:PW SENTINEL9@public-api.test/"},
		{"c_bad_percent_escape", "https://u:PWSENTINEL9%zz@public-api.test/"},
		{"d_missing_scheme", "u:PWSENTINEL9@public-api.test:11434"},
		{"e_missing_scheme_token_in_user", "PWSENTINEL9@public-api.test"},
		// [F221-11] hostless shapes: parse OK, empty Host.
		{"f_hostless_opaque", "https:TOKENSENTINEL9@gw.example"},
		{"g_hostless_one_slash", "https:/TOKENSENTINEL9@gw.example"},
		{"h_hostless_three_slash", "https:///TOKENSENTINEL9@gw.example"},
		{"i_hostless_user_pass", "https:u:PWSENTINEL9@gw.example"},
		// [F222-01] "@" not parsed as userinfo: non-empty Host, User nil.
		{"j_slash_in_user_token", "https://TOKENSENTINEL9/x@gw.example"},
		{"k_port_digits_then_slash", "https://u:1234/PWSENTINEL9@gw.example"},
		// [F222-05] userinfo parsed, password's unencoded "@" spills into path / query.
		{"l_pw_at_then_slash", "https://u:p@h/PWSENTINEL9@gw.example"},
		{"m_pw_at_then_query", "https://u:p@h?PWSENTINEL9@gw.example"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewOpenAICompatibleEmbeddingClient(tc.url, "m", "")
			if err == nil {
				t.Fatalf("want a config error, got client %v", c)
			}
			if strings.Contains(err.Error(), "SENTINEL9") {
				t.Errorf("error echoes the secret: %q", err.Error())
			}
		})
	}
}

// [SE221-09] TestOpenAICompatibleEmbedding_SE221_09_UserinfoNotInTransportError builds
// through the public constructor and fails at the transport; neither the error
// text nor the endpoint may carry the BASE_URL userinfo.
func TestOpenAICompatibleEmbedding_SE221_09_UserinfoNotInTransportError(t *testing.T) {
	for _, tc := range []struct{ name, baseURL string }{
		{"token-as-user", "http://TOKENSENTINEL9@127.0.0.1:1"},
		{"user-pass", "http://u:PWSENTINEL9@127.0.0.1:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewOpenAICompatibleEmbeddingClient(tc.baseURL, "m", "")
			if err != nil || c == nil {
				t.Fatalf("construct: c=%v err=%v", c, err)
			}
			if strings.Contains(c.endpoint, "SENTINEL9") {
				t.Errorf("endpoint carries userinfo: %q", c.endpoint)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err = c.Embed(ctx, "hello")
			if err == nil {
				t.Fatal("expected a transport error")
			}
			if strings.Contains(err.Error(), "SENTINEL9") {
				t.Errorf("error text carries userinfo: %q", err.Error())
			}
		})
	}
}

// [SE221-09] TestOpenAICompatibleEmbedding_SE221_09_BasicAuthFromUserinfo pins that the
// userinfo still reaches the server as the Basic header net/http used to derive,
// and that an APIKey keeps priority.
func TestOpenAICompatibleEmbedding_SE221_09_BasicAuthFromUserinfo(t *testing.T) {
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
				_, _ = w.Write([]byte(makeOpenAIEmbedResponse([]float32{0.1, 0.2})))
			}))
			defer srv.Close()
			c, err := NewOpenAICompatibleEmbeddingClient("http://"+tc.userinfo+srv.Listener.Addr().String(), "m", tc.apiKey)
			if err != nil || c == nil {
				t.Fatalf("construct: c=%v err=%v", c, err)
			}
			c.http = &http.Client{Timeout: openAIEmbedTimeout}
			if _, err := c.Embed(context.Background(), "hello"); err != nil {
				t.Fatalf("Embed: %v", err)
			}
			if gotAuth != tc.want {
				t.Errorf("Authorization = %q, want %q", gotAuth, tc.want)
			}
		})
	}
}

// [SE221-09] TestOpenAICompatibleEmbedding_SE221_09_NoUserinfoEndpointUnchanged pins that
// a BASE_URL without userinfo keeps the byte-for-byte pre-fix endpoint.
func TestOpenAICompatibleEmbedding_SE221_09_NoUserinfoEndpointUnchanged(t *testing.T) {
	for _, baseURL := range []string{"http://localhost:11434/", "http://10.0.0.5:8000/proxy", "HTTP://localhost:11434"} {
		c, err := NewOpenAICompatibleEmbeddingClient(baseURL, "m", "")
		if err != nil || c == nil {
			t.Fatalf("%q: c=%v err=%v", baseURL, c, err)
		}
		if want := strings.TrimRight(baseURL, "/") + "/v1/embeddings"; c.endpoint != want {
			t.Errorf("%q: endpoint = %q, want %q", baseURL, c.endpoint, want)
		}
	}
}

// [F221-11] TestOpenAICompatibleEmbedding_SE221_11_HostlessBaseURL pins that
// BASE_URL shapes which parse cleanly but carry no host are refused at
// construction with the fixed error, and the credential never appears in it.
func TestOpenAICompatibleEmbedding_SE221_11_HostlessBaseURL(t *testing.T) {
	const want = "openai-compatible-embed: BASE_URL must be an http:// or https:// URL"
	for _, tc := range []struct{ name, baseURL string }{
		{"opaque", "https:TOKENSENTINEL9@gw.example"},
		{"one_slash", "https:/TOKENSENTINEL9@gw.example"},
		{"three_slash", "https:///TOKENSENTINEL9@gw.example"},
		{"user_pass", "https:u:PWSENTINEL9@gw.example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewOpenAICompatibleEmbeddingClient(tc.baseURL, "m", "")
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

// [F222-01] TestOpenAICompatibleEmbedding_SE222_01_AtWithoutUserinfo pins that
// an "@" url.Parse did not take as userinfo (credential with an unencoded
// / ? or #) is refused with the fixed error, while ordinary shapes still build.
func TestOpenAICompatibleEmbedding_SE222_01_AtWithoutUserinfo(t *testing.T) {
	const want = "openai-compatible-embed: BASE_URL must be an http:// or https:// URL"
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
			c, err := NewOpenAICompatibleEmbeddingClient(tc.baseURL, "m", "")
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

// [F221-10] TestOpenAICompatibleEmbedding_SE221_10_RedirectAuth calls the CheckRedirect of the client the
// public constructor built (the one net/http invokes while following a
// redirect) and asserts what happens to Authorization on the next hop.
// CheckRedirect's own return value is ignored: IsSafeURL may need DNS, and
// the header strip runs before it.
func TestOpenAICompatibleEmbedding_SE221_10_RedirectAuth(t *testing.T) {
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
			c, err := NewOpenAICompatibleEmbeddingClient(tc.baseURL, "m", tc.apiKey)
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
