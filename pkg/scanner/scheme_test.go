package scanner

import (
	"bufio"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/praetorian-inc/julius/pkg/probe"
	"github.com/praetorian-inc/julius/probes"
)

// bare returns an httptest server's address as a user would type it: host:port, no scheme.
func bare(serverURL string) string {
	return strings.TrimPrefix(strings.TrimPrefix(serverURL, "http://"), "https://")
}

func TestHasScheme(t *testing.T) {
	assert.True(t, HasScheme("http://example.com"))
	assert.True(t, HasScheme("https://example.com:8443"))
	assert.True(t, HasScheme("  https://example.com"))
	assert.False(t, HasScheme("example.com:8080"))
	assert.False(t, HasScheme("192.168.1.100:11434"))
	assert.False(t, HasScheme(""))
}

func TestResolveScheme_PlainHTTPServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	s := NewScanner(WithTimeout(2 * time.Second))
	target := NormalizeTarget(bare(srv.URL))
	require.True(t, strings.HasPrefix(target, "https://"))

	assert.Equal(t, srv.URL, s.ResolveScheme(target), "a plain-HTTP server addressed bare should resolve to http://")
}

func TestResolveScheme_PlainHTTPServerMatchesProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte("Ollama is running"))
		case "/api/tags":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"models":[{"name":"llama3:8b","details":{"family":"llama","families":["llama"]}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	loaded, err := probe.LoadProbesFromFS(probes.EmbeddedProbes, ".")
	require.NoError(t, err)

	s := NewScanner(WithTimeout(2 * time.Second))
	target := NormalizeTarget(bare(srv.URL))

	assert.Empty(t, s.Scan(target, loaded, false), "over https:// the plain-HTTP server cannot match anything")

	resolved := s.ResolveScheme(target)
	require.Equal(t, srv.URL, resolved)

	results := s.Scan(resolved, loaded, false)
	require.NotEmpty(t, results)
	assert.Equal(t, "ollama", results[0].Service)
	assert.Equal(t, []string{"llama3:8b"}, results[0].Models)
}

func TestResolveScheme_TLSServerStaysHTTPS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	s := NewScanner(WithTimeout(2*time.Second), WithTLSConfig(&tls.Config{InsecureSkipVerify: true})) //nolint:gosec // test server uses a self-signed certificate
	target := NormalizeTarget(bare(srv.URL))

	assert.Equal(t, srv.URL, s.ResolveScheme(target))
}

func TestResolveScheme_TLSServerWithUntrustedCertStaysHTTPS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// Default verification fails on the self-signed certificate, which still
	// proves the server speaks TLS.
	s := NewScanner(WithTimeout(2 * time.Second))
	target := NormalizeTarget(bare(srv.URL))

	assert.Equal(t, srv.URL, s.ResolveScheme(target))
}

// A plain-HTTP server that drops the connection on a TLS ClientHello instead of
// answering it still resolves to http:// through the second, plain request.
func TestResolveScheme_ServerClosesOnTLSHandshake(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()

	gotHeader := make(chan string, 1)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				r := bufio.NewReader(c)
				first, err := r.Peek(1)
				if err != nil || first[0] == 0x16 { // 0x16 starts a TLS handshake record
					return
				}
				req, err := http.ReadRequest(r)
				if err != nil {
					return
				}
				_ = req.Body.Close()
				gotHeader <- req.Header.Get("X-Test")
				_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok"))
			}(conn)
		}
	}()

	s := NewScanner(WithTimeout(2*time.Second), WithHeaders(map[string]string{"X-Test": "yes"}))
	addr := ln.Addr().String()

	assert.Equal(t, "http://"+addr, s.ResolveScheme(NormalizeTarget(addr)))
	assert.Equal(t, "yes", <-gotHeader, "the plain-HTTP check should send the scanner's global headers")
}

func TestResolveScheme_ClosedPortStaysHTTPS(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())

	s := NewScanner(WithTimeout(2 * time.Second))
	target := NormalizeTarget(addr)

	assert.Equal(t, target, s.ResolveScheme(target))
}

func TestResolveScheme_LeavesOtherTargetsAlone(t *testing.T) {
	s := NewScanner(WithTimeout(2 * time.Second))
	for _, target := range []string{
		"http://127.0.0.1:1",          // already plain HTTP
		"https://example.invalid",     // no explicit port
		"https://example.invalid:443", // the HTTPS port
		"not a url\x7f",               // unparsable
	} {
		assert.Equal(t, target, s.ResolveScheme(target), target)
	}
}
