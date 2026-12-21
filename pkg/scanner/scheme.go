package scanner

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
)

// ResolveScheme picks the scheme for a target the user gave without one.
//
// NormalizeTarget turns a bare "host:port" into "https://host:port", which
// misses the many self-hosted LLM servers (Ollama, vLLM, llama.cpp) that
// listen on plain HTTP. ResolveScheme makes one HTTPS request to the target
// and returns the "http://" form instead when the server turns out to speak
// plain HTTP. It returns target unchanged when:
//   - target is not https://, or has no explicit port, or uses port 443;
//   - the HTTPS request succeeds (any status code);
//   - the failure shows the server speaks TLS (a certificate error or a TLS
//     alert), the port is unreachable, or the request timed out;
//   - a plain-HTTP request fails as well.
//
// Only call it for targets that had no scheme (see HasScheme): an explicit
// https:// must stay as given. The requests use the scanner's client, so they
// honour its timeout, proxy, TLS settings and global headers. Redirects are
// not followed.
func (s *Scanner) ResolveScheme(target string) string {
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || u.Port() == "" || u.Port() == "443" {
		return target
	}

	plain := *u
	plain.Scheme = "http"
	plainTarget := plain.String()

	httpsErr := s.reachable(target)
	switch {
	case httpsErr == nil:
		return target
	case errors.Is(httpsErr, http.ErrSchemeMismatch):
		// The server answered the TLS handshake with an HTTP response.
		slog.Debug("Target speaks plain HTTP", "target", target, "using", plainTarget)
		return plainTarget
	case speaksTLS(httpsErr) || unreachable(httpsErr):
		return target
	}

	// Some plain-HTTP servers close the connection on a TLS handshake instead
	// of answering it. Try plain HTTP once before giving up on it.
	if s.reachable(plainTarget) == nil {
		slog.Debug("Target speaks plain HTTP", "target", target, "using", plainTarget, "https_error", httpsErr)
		return plainTarget
	}
	return target
}

// reachable reports whether a GET to target gets any HTTP response.
func (s *Scanner) reachable(target string) error {
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	for key, value := range s.headers {
		req.Header.Set(key, value)
	}

	client := *s.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// speaksTLS reports whether err shows that the server completed enough of a
// TLS handshake to present a certificate or send a TLS alert.
func speaksTLS(err error) bool {
	var (
		certErr     *tls.CertificateVerificationError
		unknownAuth x509.UnknownAuthorityError
		hostnameErr x509.HostnameError
		invalidCert x509.CertificateInvalidError
		alertErr    tls.AlertError
		opErr       *net.OpError
	)
	switch {
	case errors.As(err, &certErr), errors.As(err, &unknownAuth),
		errors.As(err, &hostnameErr), errors.As(err, &invalidCert),
		errors.As(err, &alertErr):
		return true
	case errors.As(err, &opErr) && opErr.Op == "remote error":
		// crypto/tls reports alerts sent by the server this way.
		return true
	}
	return false
}

// unreachable reports whether err means nothing answered on the port, or the
// request timed out. Retrying over plain HTTP would only repeat the wait.
func unreachable(err error) bool {
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
