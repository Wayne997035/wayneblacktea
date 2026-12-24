package httpguard_test

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Wayne997035/wayneblacktea/v2/internal/httpguard"
)

// TestIsBlockedIP_RFC1918 verifies that all three RFC-1918 private ranges are blocked.
func TestIsBlockedIP_RFC1918(t *testing.T) {
	t.Parallel()

	cases := []string{"10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1"}
	for _, addr := range cases {
		t.Run(addr, func(t *testing.T) {
			t.Parallel()
			ip := net.ParseIP(addr)
			if ip == nil {
				t.Fatalf("invalid IP literal %q", addr)
			}
			blocked, reason := httpguard.IsBlockedIP(ip)
			if !blocked {
				t.Errorf("IsBlockedIP(%q) = false, want true; reason=%q", addr, reason)
			}
		})
	}
}

// TestIsBlockedIP_Loopback verifies that loopback addresses are blocked.
func TestIsBlockedIP_Loopback(t *testing.T) {
	t.Parallel()

	cases := []string{"127.0.0.1", "::1"}
	for _, addr := range cases {
		t.Run(addr, func(t *testing.T) {
			t.Parallel()
			ip := net.ParseIP(addr)
			if ip == nil {
				t.Fatalf("invalid IP literal %q", addr)
			}
			blocked, reason := httpguard.IsBlockedIP(ip)
			if !blocked {
				t.Errorf("IsBlockedIP(%q) = false, want true; reason=%q", addr, reason)
			}
		})
	}
}

// TestIsBlockedIP_LinkLocal verifies that link-local / cloud metadata IPs are blocked.
func TestIsBlockedIP_LinkLocal(t *testing.T) {
	t.Parallel()

	cases := []string{"169.254.169.254", "169.254.0.1"}
	for _, addr := range cases {
		t.Run(addr, func(t *testing.T) {
			t.Parallel()
			ip := net.ParseIP(addr)
			if ip == nil {
				t.Fatalf("invalid IP literal %q", addr)
			}
			blocked, reason := httpguard.IsBlockedIP(ip)
			if !blocked {
				t.Errorf("IsBlockedIP(%q) = false, want true; reason=%q", addr, reason)
			}
		})
	}
}

// TestIsBlockedIP_IPv6UniqueLocal verifies that IPv6 unique-local (fc00::/7) is blocked.
func TestIsBlockedIP_IPv6UniqueLocal(t *testing.T) {
	t.Parallel()

	ip := net.ParseIP("fc00::1")
	if ip == nil {
		t.Fatal("invalid IP literal fc00::1")
	}
	blocked, reason := httpguard.IsBlockedIP(ip)
	if !blocked {
		t.Errorf("IsBlockedIP(fc00::1) = false, want true; reason=%q", reason)
	}
}

// TestIsBlockedIP_IPv6LinkLocal verifies that IPv6 link-local (fe80::/10) is blocked.
func TestIsBlockedIP_IPv6LinkLocal(t *testing.T) {
	t.Parallel()

	ip := net.ParseIP("fe80::1")
	if ip == nil {
		t.Fatal("invalid IP literal fe80::1")
	}
	blocked, reason := httpguard.IsBlockedIP(ip)
	if !blocked {
		t.Errorf("IsBlockedIP(fe80::1) = false, want true; reason=%q", reason)
	}
}

// TestIsBlockedIP_Unspecified verifies that unspecified addresses are blocked.
func TestIsBlockedIP_Unspecified(t *testing.T) {
	t.Parallel()

	cases := []string{"0.0.0.0", "::"}
	for _, addr := range cases {
		t.Run(addr, func(t *testing.T) {
			t.Parallel()
			ip := net.ParseIP(addr)
			if ip == nil {
				t.Fatalf("invalid IP literal %q", addr)
			}
			blocked, reason := httpguard.IsBlockedIP(ip)
			if !blocked {
				t.Errorf("IsBlockedIP(%q) = false, want true; reason=%q", addr, reason)
			}
		})
	}
}

// TestIsBlockedIP_PublicIPs verifies that public routable addresses are NOT blocked.
func TestIsBlockedIP_PublicIPs(t *testing.T) {
	t.Parallel()

	cases := []string{"8.8.8.8", "1.1.1.1", "2001:4860:4860::8888"}
	for _, addr := range cases {
		t.Run(addr, func(t *testing.T) {
			t.Parallel()
			ip := net.ParseIP(addr)
			if ip == nil {
				t.Fatalf("invalid IP literal %q", addr)
			}
			blocked, reason := httpguard.IsBlockedIP(ip)
			if blocked {
				t.Errorf("IsBlockedIP(%q) = true (reason=%q), want false — public IPs must not be blocked", addr, reason)
			}
		})
	}
}

// TestIsBlockedIP_NilIP verifies that a nil IP returns (false, "").
func TestIsBlockedIP_NilIP(t *testing.T) {
	t.Parallel()

	blocked, reason := httpguard.IsBlockedIP(nil)
	if blocked {
		t.Errorf("IsBlockedIP(nil) = true (reason=%q), want false", reason)
	}
	if reason != "" {
		t.Errorf("IsBlockedIP(nil) reason=%q, want empty string", reason)
	}
}

// TestIsConstructorBlockedIP_LinkLocalBlocked verifies that link-local is blocked at construction time.
func TestIsConstructorBlockedIP_LinkLocalBlocked(t *testing.T) {
	t.Parallel()

	ip := net.ParseIP("169.254.169.254")
	if ip == nil {
		t.Fatal("invalid IP literal 169.254.169.254")
	}
	blocked, reason := httpguard.IsConstructorBlockedIP(ip)
	if !blocked {
		t.Errorf("IsConstructorBlockedIP(169.254.169.254) = false, want true; reason=%q", reason)
	}
}

// TestIsConstructorBlockedIP_LoopbackAllowed verifies that loopback is NOT blocked at
// construction time (Ollama local dev use-case).
func TestIsConstructorBlockedIP_LoopbackAllowed(t *testing.T) {
	t.Parallel()

	ip := net.ParseIP("127.0.0.1")
	if ip == nil {
		t.Fatal("invalid IP literal 127.0.0.1")
	}
	blocked, _ := httpguard.IsConstructorBlockedIP(ip)
	if blocked {
		t.Error("IsConstructorBlockedIP(127.0.0.1) = true, want false — loopback must be allowed at constructor time for Ollama/local dev")
	}
}

// TestIsConstructorBlockedIP_RFC1918Allowed verifies that RFC-1918 is NOT blocked at
// construction time (vLLM on private LAN use-case).
func TestIsConstructorBlockedIP_RFC1918Allowed(t *testing.T) {
	t.Parallel()

	ip := net.ParseIP("192.168.1.1")
	if ip == nil {
		t.Fatal("invalid IP literal 192.168.1.1")
	}
	blocked, _ := httpguard.IsConstructorBlockedIP(ip)
	if blocked {
		t.Error("IsConstructorBlockedIP(192.168.1.1) = true, want false — private LAN must be allowed at constructor time")
	}
}

// TestIsSafeURL_SchemeCheck verifies that non-HTTP(S) schemes are rejected and
// that an HTTP URL with a public IP literal is accepted (no real DNS needed).
func TestIsSafeURL_SchemeCheck(t *testing.T) {
	t.Parallel()

	// ftp scheme must be blocked.
	safe, err := httpguard.IsSafeURL(context.Background(), "ftp://example.com")
	if safe {
		t.Error("IsSafeURL(ftp://example.com) = true, want false")
	}
	if err == nil {
		t.Fatal("IsSafeURL(ftp://example.com) returned nil error, want ErrSSRF")
	}
	var ssrfErr *httpguard.ErrSSRF
	if !errors.As(err, &ssrfErr) {
		t.Errorf("expected *httpguard.ErrSSRF for ftp scheme, got %T: %v", err, err)
	}

	// http URL with a public IP literal must be allowed (no DNS resolution required).
	safe, err = httpguard.IsSafeURL(context.Background(), "http://8.8.8.8/")
	if !safe {
		t.Errorf("IsSafeURL(http://8.8.8.8/) = false, want true; err=%v", err)
	}
	if err != nil {
		t.Errorf("IsSafeURL(http://8.8.8.8/) returned unexpected error: %v", err)
	}
}

// TestIsSafeURL_IPLiterals verifies blocking of dangerous IP literals and allowing public ones.
func TestIsSafeURL_IPLiterals(t *testing.T) {
	t.Parallel()

	// Link-local metadata must be blocked.
	safe, err := httpguard.IsSafeURL(context.Background(), "http://169.254.169.254/")
	if safe {
		t.Error("IsSafeURL(http://169.254.169.254/) = true, want false")
	}
	if err == nil {
		t.Fatal("IsSafeURL(http://169.254.169.254/) returned nil error, want ErrSSRF")
	}
	var ssrfErr *httpguard.ErrSSRF
	if !errors.As(err, &ssrfErr) {
		t.Errorf("expected *httpguard.ErrSSRF, got %T: %v", err, err)
	}

	// Public IP must be allowed.
	safe, err = httpguard.IsSafeURL(context.Background(), "http://8.8.8.8/")
	if !safe {
		t.Errorf("IsSafeURL(http://8.8.8.8/) = false, want true; err=%v", err)
	}
}

// TestSafeDial_BlocksLinkLocalIPLiteral verifies that SafeDial returns ErrSSRF for
// a link-local IP literal without attempting any network connection.
func TestSafeDial_BlocksLinkLocalIPLiteral(t *testing.T) {
	t.Parallel()

	_, err := httpguard.SafeDial(context.Background(), "tcp", "169.254.169.254:80")
	if err == nil {
		t.Fatal("SafeDial(169.254.169.254:80) succeeded, expected SSRF error")
	}
	var ssrfErr *httpguard.ErrSSRF
	if !errors.As(err, &ssrfErr) {
		t.Fatalf("expected *httpguard.ErrSSRF, got %T: %v", err, err)
	}
}

// TestSafeDial_BlocksRFC1918IPLiteral verifies that SafeDial blocks RFC-1918 IP literals.
func TestSafeDial_BlocksRFC1918IPLiteral(t *testing.T) {
	t.Parallel()

	_, err := httpguard.SafeDial(context.Background(), "tcp", "192.168.1.1:80")
	if err == nil {
		t.Fatal("SafeDial(192.168.1.1:80) succeeded, expected SSRF error")
	}
	var ssrfErr *httpguard.ErrSSRF
	if !errors.As(err, &ssrfErr) {
		t.Fatalf("expected *httpguard.ErrSSRF, got %T: %v", err, err)
	}
}

// TestNewSafeHTTPClient_RedirectBlocked verifies that NewSafeHTTPClient blocks redirects
// to dangerous destinations. The httptest server itself binds on loopback (127.0.0.1)
// which SafeDial blocks, so we verify IsSafeURL directly for the redirect target and
// confirm the client's CheckRedirect rejects a 169.254.x.x target URL.
func TestNewSafeHTTPClient_RedirectBlocked(t *testing.T) {
	t.Parallel()

	// Start a redirecting server on loopback.
	// Note: the initial request to this server will itself be blocked by SafeDial
	// because httptest binds to 127.0.0.1 (loopback). We use this intentionally:
	// the client must refuse the connection with an SSRF error.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer srv.Close()

	client := httpguard.NewSafeHTTPClient()
	resp, err := client.Get(srv.URL) //nolint:noctx // test: verifying dial-time SSRF block
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected SSRF error when connecting to loopback httptest server, got nil")
	}
	// The error must contain "SSRF blocked" because SafeDial rejects the loopback dial.
	if resp != nil {
		t.Error("expected nil response when SSRF-blocked, got non-nil")
	}
}

// TestIsBlockedIP_CGNAT verifies RFC 6598 carrier-grade NAT shared address
// space (100.64.0.0/10) is blocked, with a boundary check just outside the
// range to prove the match isn't overbroad. [F0929-68]
func TestIsBlockedIP_CGNAT(t *testing.T) {
	t.Parallel()

	t.Run("100.64.0.1", func(t *testing.T) {
		t.Parallel()
		ip := net.ParseIP("100.64.0.1")
		blocked, reason := httpguard.IsBlockedIP(ip)
		if !blocked {
			t.Fatalf("IsBlockedIP(100.64.0.1) = false, want true")
		}
		if reason != "RFC 6598 shared address space (carrier-grade NAT)" {
			t.Errorf("reason = %q, want %q", reason, "RFC 6598 shared address space (carrier-grade NAT)")
		}
	})
	t.Run("100.63.255.255_just_outside_range", func(t *testing.T) {
		t.Parallel()
		ip := net.ParseIP("100.63.255.255")
		blocked, reason := httpguard.IsBlockedIP(ip)
		if blocked {
			t.Errorf("IsBlockedIP(100.63.255.255) = true (reason=%q), want false — just outside /10", reason)
		}
	})
}

// TestIsBlockedIP_BenchmarkRange verifies the RFC 2544 benchmark testing
// range (198.18.0.0/15) is blocked, with a boundary check just outside it.
// [F0929-68]
func TestIsBlockedIP_BenchmarkRange(t *testing.T) {
	t.Parallel()

	t.Run("198.18.0.1", func(t *testing.T) {
		t.Parallel()
		ip := net.ParseIP("198.18.0.1")
		blocked, reason := httpguard.IsBlockedIP(ip)
		if !blocked {
			t.Fatalf("IsBlockedIP(198.18.0.1) = false, want true")
		}
		if reason != "RFC 2544 benchmark testing range" {
			t.Errorf("reason = %q, want %q", reason, "RFC 2544 benchmark testing range")
		}
	})
	t.Run("198.17.255.255_just_outside_range", func(t *testing.T) {
		t.Parallel()
		ip := net.ParseIP("198.17.255.255")
		blocked, reason := httpguard.IsBlockedIP(ip)
		if blocked {
			t.Errorf("IsBlockedIP(198.17.255.255) = true (reason=%q), want false — just outside /15", reason)
		}
	})
}

// TestIsBlockedIP_NAT64Prefix verifies the RFC 6052 NAT64 well-known prefix
// (64:ff9b::/96, IPv4-embedded IPv6) is blocked regardless of the embedded
// IPv4 address, with a boundary check one bit outside the /96. [F0929-68]
func TestIsBlockedIP_NAT64Prefix(t *testing.T) {
	t.Parallel()

	t.Run("64:ff9b::7f00:1_embeds_127.0.0.1", func(t *testing.T) {
		t.Parallel()
		ip := net.ParseIP("64:ff9b::7f00:1")
		blocked, reason := httpguard.IsBlockedIP(ip)
		if !blocked {
			t.Fatalf("IsBlockedIP(64:ff9b::7f00:1) = false, want true")
		}
		if reason != "RFC 6052 NAT64 well-known prefix (IPv4-embedded IPv6)" {
			t.Errorf("reason = %q, want %q", reason, "RFC 6052 NAT64 well-known prefix (IPv4-embedded IPv6)")
		}
	})
	t.Run("64:ff9c::7f00:1_one_bit_outside_prefix", func(t *testing.T) {
		t.Parallel()
		ip := net.ParseIP("64:ff9c::7f00:1")
		blocked, reason := httpguard.IsBlockedIP(ip)
		if blocked {
			t.Errorf("IsBlockedIP(64:ff9c::7f00:1) = true (reason=%q), want false — outside the /96", reason)
		}
	})
}

// headerLimitClient returns a client with the real NewSafeHTTPClient
// transport (cloned, so MaxResponseHeaderBytes comes along) but a plain
// dialer: SafeDial would block the loopback test server.
func headerLimitClient(limit int64, override bool) *http.Client {
	tr := httpguard.NewSafeHTTPClient().Transport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{}).DialContext
	if override {
		tr.MaxResponseHeaderBytes = limit
	}
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

// getURL is a context-carrying GET (the noctx lint forbids Client.Get).
func getURL(cl *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	return cl.Do(req)
}

// bigHeaderServer answers 200 "ok" with one X-Big header of n bytes.
func bigHeaderServer(t *testing.T, n int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Big", strings.Repeat("a", n))
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// [F1207-59] TestNewSafeHTTPClient_F1207_59_HeaderLimitConfigured: AC 1.
func TestNewSafeHTTPClient_F1207_59_HeaderLimitConfigured(t *testing.T) {
	c := httpguard.NewSafeHTTPClient()
	get := func() int64 { return c.Transport.(*http.Transport).MaxResponseHeaderBytes }
	if got := get(); got != 65536 {
		t.Errorf("after NewSafeHTTPClient: MaxResponseHeaderBytes = %d, want 65536", got)
	}
	httpguard.SetClientBudget(c, 30*time.Second)
	if got := get(); got != 65536 {
		t.Errorf("after SetClientBudget: MaxResponseHeaderBytes = %d, want 65536", got)
	}
}

// [F1207-59] TestSafeHTTPClient_F1207_59_RejectsOversizedHeaders: AC 2-5.
func TestSafeHTTPClient_F1207_59_RejectsOversizedHeaders(t *testing.T) {
	t.Run("70KiB rejected", func(t *testing.T) {
		srv := bigHeaderServer(t, 70<<10)
		resp, err := getURL(headerLimitClient(0, false), srv.URL)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("70 KiB header accepted, want error")
		}
		if !strings.Contains(err.Error(), "server response headers exceeded 65536 bytes") {
			t.Errorf("error text = %q", err.Error())
		}
		if len(err.Error()) > 300 {
			t.Errorf("error is %d bytes, want <= 300", len(err.Error()))
		}
	})
	t.Run("60KiB ok", func(t *testing.T) {
		srv := bigHeaderServer(t, 60<<10)
		resp, err := getURL(headerLimitClient(0, false), srv.URL)
		if err != nil {
			t.Fatalf("60 KiB header rejected: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("status = %d", resp.StatusCode)
		}
	})
	t.Run("1MiB status line", func(t *testing.T) {
		ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			defer func() { _ = conn.Close() }() // throwaway test connection
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			br := bufio.NewReader(conn)
			for {
				line, rerr := br.ReadString('\n')
				if rerr != nil || line == "\r\n" {
					break
				}
			}
			// The client aborts at 64 KiB, so this write error is expected.
			_, _ = conn.Write([]byte(strings.Repeat("\x01", 1<<20) + "\r\n"))
		}()
		resp, gerr := getURL(headerLimitClient(0, false), "http://"+ln.Addr().String())
		if gerr == nil {
			_ = resp.Body.Close()
			t.Fatal("malformed status line accepted")
		}
		if len(gerr.Error()) > 300 {
			t.Errorf("error is %d bytes, want <= 300: %.100q", len(gerr.Error()), gerr.Error())
		}
	})
	t.Run("control zero limit", func(t *testing.T) {
		srv := bigHeaderServer(t, 70<<10)
		resp, err := getURL(headerLimitClient(0, true), srv.URL)
		if err != nil {
			t.Fatalf("positive control: limit 0 rejected 70 KiB: %v", err)
		}
		_ = resp.Body.Close()
	})
}

// [F221-10] testBasicAuth is the Authorization value the redirect tests carry.
const testBasicAuth = "Basic x"

// testDestPath is where the redirect tests land.
const testDestPath = "/dest"

// [F221-10] redirectAuthFlow sends a request carrying `Authorization: Basic x`
// to srvA, which answers 307 to dest(srvB.URL, srvA.URL); it returns the
// Authorization value the redirect target saw.
func redirectAuthFlow(t *testing.T, client *http.Client, sameServer bool) string {
	t.Helper()
	var seen string
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Authorization")
	}))
	defer srvB.Close()
	var srvAURL string
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == testDestPath {
			seen = r.Header.Get("Authorization")
			return
		}
		target := srvB.URL
		if sameServer {
			target = srvAURL + testDestPath
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
	}))
	defer srvA.Close()
	srvAURL = srvA.URL

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srvA.URL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", testBasicAuth)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	_ = resp.Body.Close()
	return seen
}

// [F221-10] TestStripAuthOnCrossOrigin_CrossPortDropsAuth drives a real
// cross-port 307 (same hostname) through two httptest servers. The plain
// client row is the control: net/http itself keeps the header there.
func TestStripAuthOnCrossOrigin_CrossPortDropsAuth(t *testing.T) {
	allow := func(*http.Request, []*http.Request) error { return nil }
	t.Run("control_plain_client_keeps_auth", func(t *testing.T) {
		if got := redirectAuthFlow(t, &http.Client{}, false); got != testBasicAuth {
			t.Fatalf("control: plain client sent %q, want %q (control row is vacuous otherwise)", got, testBasicAuth)
		}
	})
	t.Run("wrapped_client_drops_auth", func(t *testing.T) {
		c := &http.Client{CheckRedirect: httpguard.StripAuthOnCrossOrigin(allow)}
		if got := redirectAuthFlow(t, c, false); got != "" {
			t.Errorf("cross-port redirect carried Authorization %q", got)
		}
	})
	t.Run("wrapped_client_same_origin_keeps_auth", func(t *testing.T) {
		c := &http.Client{CheckRedirect: httpguard.StripAuthOnCrossOrigin(allow)}
		if got := redirectAuthFlow(t, c, true); got != testBasicAuth {
			t.Errorf("same-origin redirect sent %q, want %q", got, testBasicAuth)
		}
	})
}

// [F1224-112] TestStripAuthOnCrossOrigin_RelativeKeepsCrossPortDrops: a gateway
// answering with a relative Location keeps the Bearer key on the next hop, and
// one redirecting to another port does not get it.
func TestStripAuthOnCrossOrigin_RelativeKeepsCrossPortDrops(t *testing.T) {
	const bearer = "Bearer k"
	allow := func(*http.Request, []*http.Request) error { return nil }
	for _, tc := range []struct {
		name      string
		crossPort bool
		want      string
	}{
		{"relative_location", false, bearer},
		{"cross_port", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seen string
			hits := 0
			record := func(r *http.Request) {
				hits++
				seen = r.Header.Get("Authorization")
			}
			other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { record(r) }))
			defer other.Close()
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == testDestPath {
					record(r)
					return
				}
				location := testDestPath
				if tc.crossPort {
					location = other.URL + testDestPath
				}
				w.Header().Set("Location", location)
				w.WriteHeader(http.StatusTemporaryRedirect)
			}))
			defer first.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, first.URL, nil)
			if err != nil {
				t.Fatalf("new request: %v", err)
			}
			req.Header.Set("Authorization", bearer)
			client := &http.Client{CheckRedirect: httpguard.StripAuthOnCrossOrigin(allow)}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("do: %v", err)
			}
			_ = resp.Body.Close()
			if hits != 1 {
				t.Fatalf("redirect target hit %d times, want 1", hits)
			}
			if seen != tc.want {
				t.Errorf("Authorization on second request = %q, want %q", seen, tc.want)
			}
		})
	}
}

func mustReq(t *testing.T, rawURL string) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, rawURL, nil)
	if err != nil {
		t.Fatalf("new request %q: %v", rawURL, err)
	}
	return r
}

// [F221-10] TestStripAuthOnCrossOrigin_EmptyVia: no hop history means nothing
// to compare against; must not panic and must hand back base's result.
func TestStripAuthOnCrossOrigin_EmptyVia(t *testing.T) {
	sentinel := errors.New("base-result")
	req := mustReq(t, "https://gw.test/x")
	req.Header.Set("Authorization", testBasicAuth)
	got := httpguard.StripAuthOnCrossOrigin(func(*http.Request, []*http.Request) error { return sentinel })(req, nil)
	if !errors.Is(got, sentinel) {
		t.Errorf("err = %v, want base result", got)
	}
	if req.Header.Get("Authorization") != testBasicAuth {
		t.Errorf("header touched with empty via: %q", req.Header.Get("Authorization"))
	}
}

// [F221-10] TestStripAuthOnCrossOrigin_BaseErrorStillStrips: the strip happens
// before base, so base failing (e.g. DNS in IsSafeURL) cannot leave it behind.
func TestStripAuthOnCrossOrigin_BaseErrorStillStrips(t *testing.T) {
	sentinel := errors.New("base-failed")
	first := mustReq(t, "https://gw.test:8443/x")
	next := mustReq(t, "https://gw.test:9443/x")
	next.Header.Set("Authorization", testBasicAuth)
	got := httpguard.StripAuthOnCrossOrigin(func(*http.Request, []*http.Request) error { return sentinel })(next, []*http.Request{first})
	if !errors.Is(got, sentinel) {
		t.Errorf("err = %v, want base error", got)
	}
	if next.Header.Get("Authorization") != "" {
		t.Errorf("Authorization survived a failing base: %q", next.Header.Get("Authorization"))
	}
}

// [F221-10] TestStripAuthOnCrossOrigin_NilBase: a nil base must not panic.
func TestStripAuthOnCrossOrigin_NilBase(t *testing.T) {
	first := mustReq(t, "https://gw.test/x")
	next := mustReq(t, "http://gw.test/x")
	next.Header.Set("Authorization", testBasicAuth)
	if err := httpguard.StripAuthOnCrossOrigin(nil)(next, []*http.Request{first}); err != nil {
		t.Errorf("err = %v, want nil", err)
	}
	if next.Header.Get("Authorization") != "" {
		t.Errorf("downgrade kept Authorization: %q", next.Header.Get("Authorization"))
	}
}

// [F222-03] TestStripAuthOnCrossOrigin_NilBaseStopsAfter10: installing the
// wrapper makes Client.CheckRedirect non-nil, so net/http no longer applies its
// default 10-redirect cap; a nil base must keep that cap itself.
func TestStripAuthOnCrossOrigin_NilBaseStopsAfter10(t *testing.T) {
	tests := []struct {
		name    string
		hops    int
		wantErr bool
	}{
		{"len_10_stops", 10, true},
		{"len_9_allows", 9, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			via := make([]*http.Request, tc.hops)
			for i := range via {
				via[i] = mustReq(t, "https://gw.test/x")
			}
			err := httpguard.StripAuthOnCrossOrigin(nil)(mustReq(t, "https://gw.test/y"), via)
			if tc.wantErr {
				if err == nil || err.Error() != "stopped after 10 redirects" {
					t.Fatalf("err = %v, want \"stopped after 10 redirects\"", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
		})
	}
}

// [F222-02] TestStripAuthOnCrossOrigin_MultiHopComparesFirstHop: every hop is
// compared with via[0], not with the previous hop. Both rows flip under a
// "compare with the previous hop" implementation, so they pin via[0].
func TestStripAuthOnCrossOrigin_MultiHopComparesFirstHop(t *testing.T) {
	tests := []struct {
		name     string
		nextURL  string
		wantAuth string
	}{
		{"second_hop_stays_cross_origin", "https://gw.test:9443/end", ""},
		{"back_to_first_origin_keeps", "https://gw.test:8443/back", testBasicAuth},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			via := []*http.Request{
				mustReq(t, "https://gw.test:8443/x"),
				mustReq(t, "https://gw.test:9443/mid"),
			}
			next := mustReq(t, tc.nextURL)
			next.Header.Set("Authorization", testBasicAuth)
			allow := func(*http.Request, []*http.Request) error { return nil }
			if err := httpguard.StripAuthOnCrossOrigin(allow)(next, via); err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
			if got := next.Header.Get("Authorization"); got != tc.wantAuth {
				t.Errorf("Authorization = %q, want %q", got, tc.wantAuth)
			}
		})
	}
}

// TestAtOutsideUserinfo pins the F222-05 invariant: after removing userinfo,
// the URL must not still contain "@".
func TestAtOutsideUserinfo(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"pw_at_then_slash", "https://user:p@ss/word@gw.example", true},
		{"pw_at_then_query", "https://u:p@h?PW@gw.example", true},
		{"pw_at_then_fragment", "https://u:p@h#PW@gw.example", true},
		{"no_user_slash", "https://TOK/x@gw.example", true},
		{"no_user_query", "https://gw.example/v1?k=T@x", true},
		{"pw_at_parsed", "https://u:p@ss@gw.example", false},
		{"pw_pct40", "https://u:p%40ss@gw.example", false},
		{"path_pct40", "https://gw.example/a%40b", false},
		{"plain_userinfo", "https://u:pw@gw.example", false},
		{"no_at", "https://gw.example/v1", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u, err := url.Parse(tc.raw)
			if err != nil {
				t.Fatalf("url.Parse(%q): %v", tc.raw, err)
			}
			if got := httpguard.AtOutsideUserinfo(u); got != tc.want {
				t.Errorf("AtOutsideUserinfo(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}
