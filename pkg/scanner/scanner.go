package scanner

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/idna"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	"github.com/praetorian-inc/julius/pkg/probe"
	"github.com/praetorian-inc/julius/pkg/types"
)

const (
	DefaultConcurrency           = 10
	DefaultMaxResponseSize int64 = 10 * 1024 * 1024
)

type Scanner struct {
	client          *http.Client
	cache           sync.Map
	inflight        singleflight.Group
	concurrency     int
	maxResponseSize int64
	headers         map[string]string
}

type Option func(*Scanner)

func NewScanner(opts ...Option) *Scanner {
	s := &Scanner{
		client:          &http.Client{},
		concurrency:     DefaultConcurrency,
		maxResponseSize: DefaultMaxResponseSize,
	}
	s.client.CheckRedirect = s.sameOriginRedirect
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *Scanner) sameOriginRedirect(req *http.Request, via []*http.Request) error {
	origin := via[0]
	if len(origin.Header) > 0 && (!sameOrigin(origin.URL, req.URL) || !s.sameProxyRoute(origin, req)) {
		return http.ErrUseLastResponse
	}
	if len(via) >= 10 {
		return fmt.Errorf("stopped after 10 redirects")
	}
	return nil
}

func (s *Scanner) sameProxyRoute(a, b *http.Request) bool {
	if a.URL.Host == b.URL.Host {
		return true
	}
	roundTripper := s.client.Transport
	if roundTripper == nil {
		roundTripper = http.DefaultTransport
	}
	transport, ok := roundTripper.(*http.Transport)
	if !ok || transport == nil {
		return false
	}
	if transport.Proxy == nil {
		return true
	}
	first, err := transport.Proxy(a)
	if err != nil {
		return false
	}
	next, err := transport.Proxy(b)
	if err != nil {
		return false
	}
	if first == nil || next == nil {
		return first == next
	}
	return first.String() == next.String()
}

func sameOrigin(a, b *url.URL) bool {
	port := portForURL(a)
	if a.Scheme != b.Scheme || port < 1 || port > 65535 || port != portForURL(b) {
		return false
	}
	if a.Host == b.Host {
		return a.Hostname() != ""
	}
	host := canonicalHostname(a)
	return host.dial != "" && host == canonicalHostname(b)
}

type originHostname struct {
	dial      string
	authority string
}

func canonicalHostname(u *url.URL) originHostname {
	host := u.Hostname()
	if addr, err := netip.ParseAddr(host); err == nil {
		ip := addr.String()
		return originHostname{dial: ip, authority: ip}
	}
	if strings.HasPrefix(u.Host, "[") {
		return originHostname{}
	}
	authority, err := httpguts.PunycodeHostPort(host)
	if err != nil {
		return originHostname{}
	}
	dial := authority
	if authority != host {
		dial, err = idna.Lookup.ToASCII(host)
		if err != nil {
			return originHostname{}
		}
	}
	return originHostname{dial: strings.ToLower(dial), authority: strings.ToLower(authority)}
}

func (s *Scanner) ScanAll(targets []string, probes []*types.Probe, augustus bool) []types.Result {
	var results []types.Result

	for _, target := range targets {
		targetResults := s.Scan(target, probes, augustus)
		results = append(results, targetResults...)
	}

	return results
}

func (s *Scanner) Scan(target string, probes []*types.Probe, augustus bool) []types.Result {
	var (
		results   []types.Result
		resultsMu sync.Mutex
	)

	g, ctx := errgroup.WithContext(context.Background())
	g.SetLimit(s.concurrency)

	for _, p := range probes {
		g.Go(func() error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}

			matched, mr := s.matchProbe(target, p)
			if !matched {
				return nil
			}

			result := types.Result{
				Target:         target + mr.Request.Path,
				Service:        p.Name,
				MatchedRequest: mr.Request.Path,
				Category:       p.Category,
				Specificity:    p.GetSpecificity(),
				AuthRequired:   mr.StatusCode == http.StatusUnauthorized || mr.StatusCode == http.StatusForbidden,
			}

			if p.Extract != nil && mr.Body != nil {
				result.Metadata = extractFromBody(mr.Body, p.Extract)
			}

			if p.Models != nil {
				// A failed model listing does not undo the match. Auth-gated
				// services (Azure OpenAI, AWS Bedrock, Databricks) match on the
				// 401/403 of the same path the models fetch uses, so it always fails
				// for them; reporting it as Error made consumers drop the result.
				models, err := s.fetchModels(target, p.Models)
				if err != nil {
					result.ModelsError = err.Error()
				}
				result.Models = models
			}

			if augustus {
				result.GeneratorConfigs = p.BuildGeneratorConfigs(target, result.Models)
				mergeGeneratorMetadata(result.GeneratorConfigs, result.Metadata)
			}

			resultsMu.Lock()
			results = append(results, result)
			resultsMu.Unlock()

			return nil
		})
	}

	_ = g.Wait()

	// Sort by specificity (highest first)
	sort.SliceStable(results, func(i, j int) bool {
		return results[i].Specificity > results[j].Specificity
	})

	return results
}

func mergeGeneratorMetadata(configs []types.GeneratorConfig, metadata map[string]string) {
	if len(metadata) == 0 {
		return
	}
	for i := range configs {
		extra := maps.Clone(metadata)
		maps.Copy(extra, configs[i].Extra)
		configs[i].Extra = extra
	}
}

type matchResult struct {
	Request    types.Request
	StatusCode int
	Body       []byte
}

func (s *Scanner) matchProbe(target string, p *types.Probe) (bool, matchResult) {
	if p.RequiresAll() {
		return s.matchProbeAll(target, p)
	}
	return s.matchProbeAny(target, p)
}

func (s *Scanner) matchProbeAny(target string, p *types.Probe) (bool, matchResult) {
	for _, req := range p.Requests {
		req.ApplyDefaults()

		statusCode, body, err := s.doRequestWithStatus(target, req)
		if err != nil || statusCode == -1 {
			continue
		}

		return true, matchResult{Request: req, StatusCode: statusCode, Body: body}
	}

	return false, matchResult{}
}

func (s *Scanner) matchProbeAll(target string, p *types.Probe) (bool, matchResult) {
	if len(p.Requests) == 0 {
		return false, matchResult{}
	}

	var result matchResult
	for i, req := range p.Requests {
		req.ApplyDefaults()

		statusCode, body, err := s.doRequestWithStatus(target, req)
		if err != nil || statusCode == -1 {
			return false, matchResult{}
		}

		if i == 0 {
			result = matchResult{Request: req, StatusCode: statusCode, Body: body}
		}
		if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
			result.StatusCode = statusCode
		}
	}

	return true, result
}

func (s *Scanner) DoRequest(target string, req types.Request) (bool, error) {
	statusCode, _, err := s.doRequestWithStatus(target, req)
	if err != nil {
		return false, err
	}
	if statusCode == -1 {
		return false, nil
	}
	return true, nil
}

// doRequestWithStatus returns (statusCode, body, error) where statusCode == -1
// means the request failed or rules didn't parse. Callers use the status code
// to derive auth signals (401/403 → auth required). On a successful match the
// response body is returned so callers can run post-match extraction.
func (s *Scanner) doRequestWithStatus(target string, req types.Request) (int, []byte, error) {
	resp, body, err := s.doHTTPRequest(target, req.Method, req.Path, req.Body, req.Headers)
	if err != nil {
		return -1, nil, fmt.Errorf("executing request: %w", err)
	}

	rules, err := req.GetRules()
	if err != nil {
		return -1, nil, fmt.Errorf("parsing rules: %w", err)
	}

	if probe.MatchRules(resp, body, rules) {
		return resp.StatusCode, body, nil
	}
	return -1, nil, nil
}

func (s *Scanner) fetchModels(target string, cfg *types.ModelsConfig) ([]string, error) {
	resp, body, err := s.doHTTPRequest(target, cfg.Method, cfg.Path, cfg.Body, cfg.Headers)
	if err != nil {
		return nil, fmt.Errorf("models request failed: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("models request returned %d", resp.StatusCode)
	}

	return extractModels(body, cfg.Extract)
}

func (s *Scanner) doHTTPRequest(target, method, path, body string, headers map[string]string) (*http.Response, []byte, error) {
	if method == "" {
		method = "GET"
	}

	url := target + path

	var bodyBytes []byte
	var bodyReader io.Reader
	if body != "" {
		bodyBytes = []byte(body)
		bodyReader = strings.NewReader(body)
	}

	req, err := http.NewRequest(method, url, bodyReader)
	if err != nil {
		return nil, nil, fmt.Errorf("creating request: %w", err)
	}

	// Apply global headers first (user-supplied via -H flag)
	for key, value := range s.headers {
		req.Header.Set(key, value)
	}
	// Apply per-probe headers (can override global headers)
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	return s.cachedRequest(req, bodyBytes)
}

func WithTimeout(d time.Duration) Option {
	return func(s *Scanner) {
		s.client.Timeout = d
	}
}

func WithConcurrency(n int) Option {
	return func(s *Scanner) {
		if n > 0 {
			s.concurrency = n
		}
	}
}

func WithMaxResponseSize(n int64) Option {
	return func(s *Scanner) {
		if n > 0 {
			s.maxResponseSize = n
		}
	}
}

// transport returns the Scanner's *http.Transport, installing a clone of
// http.DefaultTransport the first time one is needed.
//
// Options that customise transport behaviour must go through here rather than
// assigning s.client.Transport directly: two options that each clone
// DefaultTransport would silently discard whichever ran first, making the
// result depend on the order in NewScanner's argument list.
func (s *Scanner) transport() *http.Transport {
	if tr, ok := s.client.Transport.(*http.Transport); ok && tr != nil {
		return tr
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	s.client.Transport = tr
	return tr
}

func WithTLSConfig(cfg *tls.Config) Option {
	return func(s *Scanner) {
		if cfg != nil {
			s.transport().TLSClientConfig = cfg
		}
	}
}

// WithProxy routes every probe through the given proxy. A nil URL is a no-op,
// leaving http.DefaultTransport's ProxyFromEnvironment behaviour intact.
//
// http.Transport dials socks5:// URLs natively and honours credentials in the
// URL's userinfo, so SOCKS5 needs no extra dependency here.
func WithProxy(proxyURL *url.URL) Option {
	return func(s *Scanner) {
		if proxyURL == nil {
			return
		}
		s.transport().Proxy = http.ProxyURL(proxyURL)
	}
}

func WithHeaders(headers map[string]string) Option {
	return func(s *Scanner) {
		s.headers = headers
	}
}
