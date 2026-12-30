// pkg/scanner/scanner_test.go
package scanner

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/praetorian-inc/julius/pkg/rules"
	"github.com/praetorian-inc/julius/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMergeGeneratorMetadata(t *testing.T) {
	configs := []types.GeneratorConfig{
		{Extra: map[string]string{"mode": "explicit", "preset": "kept"}},
		{},
	}
	mergeGeneratorMetadata(configs, nil)
	assert.Equal(t, map[string]string{"mode": "explicit", "preset": "kept"}, configs[0].Extra)
	assert.Nil(t, configs[1].Extra)

	metadata := map[string]string{"mode": "extracted", "protocol_version": "2025-06-18"}
	mergeGeneratorMetadata(configs, metadata)
	assert.Equal(t, map[string]string{"mode": "explicit", "preset": "kept", "protocol_version": "2025-06-18"}, configs[0].Extra)
	assert.Equal(t, map[string]string{"mode": "extracted", "protocol_version": "2025-06-18"}, configs[1].Extra)

	configs[1].Extra["mode"] = "updated"
	assert.Equal(t, "extracted", metadata["mode"])
}

func TestScan_MCPStreamMetadata(t *testing.T) {
	p := loadProbeMap(t)["mcp-server"]
	require.NotNil(t, p)
	fixture := fixtureCase{Responses: map[string]fixtureResponseSet{
		"/": {{
			Method:       http.MethodPost,
			RequestMatch: &fixtureRequestMatch{BodyContains: `"method":"initialize"`},
			Headers:      map[string]string{"Content-Type": "text/event-stream"},
			Body: "data: {\"jsonrpc\":\"2.0\",\"id\":1,\n" +
				"data: \"result\":{\"protocolVersion\":\"2025-06-18\",\"serverInfo\":{\"name\":\"test\"}}}\n\n",
		}},
	}}
	server := httptest.NewServer(fixture.handler())
	defer server.Close()

	results := NewScanner().Scan(server.URL, []*types.Probe{p}, true)
	require.Len(t, results, 1)
	assert.Equal(t, map[string]string{"protocol_version": "2025-06-18"}, results[0].Metadata)
	require.Len(t, results[0].GeneratorConfigs, 1)
	assert.Equal(t, "2025-06-18", results[0].GeneratorConfigs[0].Extra["protocol_version"])
}

func TestScanner_ConfiguredHeaderRedirects(t *testing.T) {
	var foreignRequests atomic.Int32
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		foreignRequests.Add(1)
		_, _ = io.WriteString(w, `{"data":[{"id":"model-1"}]}`)
	}))
	t.Cleanup(foreign.Close)

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/final":
			_, _ = io.WriteString(w, r.Header.Get("Accept"))
		default:
			http.Redirect(w, r, foreign.URL, http.StatusFound)
		}
	}))
	t.Cleanup(origin.Close)

	headers := map[string]string{"Accept": "application/json"}
	for _, tc := range []struct {
		name            string
		path            string
		globalHeaders   map[string]string
		probeHeaders    map[string]string
		wantStatus      int
		wantForeign     int32
		wantFinalHeader string
	}{
		{"same origin with headers", "/same", headers, nil, http.StatusOK, 0, "application/json"},
		{"foreign origin with global headers", "/foreign", headers, nil, http.StatusFound, 0, ""},
		{"foreign origin with probe headers", "/foreign", nil, headers, http.StatusFound, 0, ""},
		{"foreign origin without headers", "/foreign", nil, nil, http.StatusOK, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := foreignRequests.Load()
			scanner := NewScanner(WithHeaders(tc.globalHeaders))
			resp, body, err := scanner.doHTTPRequest(origin.URL, http.MethodGet, tc.path, "", tc.probeHeaders)
			require.NoError(t, err)
			assert.Equal(t, tc.wantStatus, resp.StatusCode)
			assert.Equal(t, tc.wantForeign, foreignRequests.Load()-before)
			if tc.wantFinalHeader != "" {
				assert.Equal(t, tc.wantFinalHeader, string(body))
			}
		})
	}

	t.Run("foreign origin with model headers", func(t *testing.T) {
		before := foreignRequests.Load()
		scanner := NewScanner()
		_, err := scanner.fetchModels(origin.URL, &types.ModelsConfig{
			Path:    "/models",
			Headers: headers,
			Extract: ".data[].id",
		})
		require.EqualError(t, err, "models request returned 302")
		assert.Equal(t, before, foreignRequests.Load())
	})
}

func TestSameOriginRedirect(t *testing.T) {
	scanner := NewScanner(func(s *Scanner) {
		s.client.Transport = &http.Transport{}
	})
	for _, tc := range []struct {
		name   string
		origin string
		next   string
		stop   bool
	}{
		{"same host", "https://example.com", "https://example.com/next", false},
		{"host case and explicit HTTPS port", "https://example.com", "https://EXAMPLE.COM:443/next", false},
		{"numeric HTTPS port", "https://example.com", "https://example.com:00443/next", false},
		{"default HTTP port", "http://example.com", "http://example.com:80/next", false},
		{"IDNA spelling", "https://bücher.example", "https://xn--bcher-kva.example/next", false},
		{"different IDNA authority", "https://bücher.example", "https://xn--caf-dma.example/next", true},
		{"IPv6 spelling", "http://[::1]", "http://[0:0:0:0:0:0:0:1]/next", false},
		{"different port", "https://example.com", "https://example.com:8443/next", true},
		{"different host", "https://example.com", "https://other.example.com/next", true},
		{"scheme upgrade", "http://example.com", "https://example.com/next", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			origin, err := http.NewRequest(http.MethodGet, tc.origin, nil)
			require.NoError(t, err)
			origin.Header.Set("Accept", "application/json")
			target, err := url.Parse(tc.next)
			require.NoError(t, err)
			err = scanner.client.CheckRedirect(&http.Request{URL: target}, []*http.Request{origin})
			if tc.stop {
				require.ErrorIs(t, err, http.ErrUseLastResponse)
			} else {
				require.NoError(t, err)
			}
		})
	}

	origin, err := http.NewRequest(http.MethodGet, "https://example.com", nil)
	require.NoError(t, err)
	via := make([]*http.Request, 10)
	for i := range via {
		via[i] = origin
	}
	require.ErrorContains(t, scanner.client.CheckRedirect(origin, via), "10 redirects")
}

func TestSameOriginRedirect_ProxyRoute(t *testing.T) {
	origin, err := http.NewRequest(http.MethodGet, "https://origin.example/start", nil)
	require.NoError(t, err)
	origin.Header.Set("Accept", "application/json")
	next, err := http.NewRequest(http.MethodGet, "https://origin.example:443/next", nil)
	require.NoError(t, err)

	for _, tc := range []struct {
		name          string
		originProxy   string
		redirectProxy string
		wantErr       error
	}{
		{"direct to proxy", "", "proxy-one.example:3128", http.ErrUseLastResponse},
		{"different proxy", "proxy-one.example:3128", "proxy-two.example:3128", http.ErrUseLastResponse},
		{"same proxy", "proxy-one.example:3128", "proxy-one.example:3128", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scanner := NewScanner(func(s *Scanner) {
				s.client.Transport = &http.Transport{
					Proxy: func(req *http.Request) (*url.URL, error) {
						host := tc.originProxy
						if req.URL.Port() != "" {
							host = tc.redirectProxy
						}
						if host == "" {
							return nil, nil
						}
						return &url.URL{Scheme: "http", Host: host}, nil
					},
				}
			})
			require.ErrorIs(t, scanner.client.CheckRedirect(next, []*http.Request{origin}), tc.wantErr)
		})
	}
}

func TestNewScanner(t *testing.T) {
	timeout := 5 * time.Second
	s := NewScanner(WithTimeout(timeout))

	require.NotNil(t, s, "NewScanner should not return nil")
	assert.NotNil(t, s.client, "Scanner.client should not be nil")
	assert.Equal(t, timeout, s.client.Timeout)
	assert.Equal(t, DefaultConcurrency, s.concurrency)
}

func TestNewScanner_DefaultConcurrency(t *testing.T) {
	s := NewScanner(WithTimeout(5*time.Second), WithConcurrency(0))
	assert.Equal(t, DefaultConcurrency, s.concurrency, "should default to 10 concurrency")

	s2 := NewScanner(WithTimeout(5*time.Second), WithConcurrency(-1))
	assert.Equal(t, DefaultConcurrency, s2.concurrency, "should default to 10 for negative values")
}

func TestDoRequest_Match(t *testing.T) {
	// Create test server that returns matching response
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Test-Header", "test-value")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("test response body"))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	req := types.Request{
		Type:   "http",
		Path:   "/",
		Method: "GET",
		RawMatch: []rules.RawRule{
			{Type: "status", Value: 200},
			{Type: "body.contains", Value: "test response"},
		},
	}

	matched, err := s.DoRequest(server.URL, req)
	require.NoError(t, err, "DoRequest should not return error")
	assert.True(t, matched, "DoRequest should return true for matching response")
}

func TestDoRequest_NoMatch(t *testing.T) {
	// Create test server that returns non-matching response
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("different body"))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	req := types.Request{
		Type:   "http",
		Path:   "/",
		Method: "GET",
		RawMatch: []rules.RawRule{
			{Type: "status", Value: 200},
			{Type: "body.contains", Value: "test response"},
		},
	}

	matched, err := s.DoRequest(server.URL, req)
	require.NoError(t, err, "DoRequest should not return error")
	assert.False(t, matched, "DoRequest should return false for non-matching response")
}

func TestDoRequest_EmptyPath(t *testing.T) {
	var receivedPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"protocolVersion":"2025-06-18","serverInfo":{"name":"test"}}`))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	req := types.Request{
		Type:   "http",
		Path:   "",
		Method: "POST",
		RawMatch: []rules.RawRule{
			{Type: "body.contains", Value: `"protocolVersion"`},
		},
	}

	matched, err := s.DoRequest(server.URL, req)
	require.NoError(t, err)
	assert.True(t, matched, "empty-path request should match against the target URL")
	assert.Equal(t, "/", receivedPath, "empty path should hit the server root")
}

func TestDoRequest_EmptyPathWithTargetPath(t *testing.T) {
	var receivedPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"protocolVersion":"2025-06-18","serverInfo":{"name":"test"}}`))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	req := types.Request{
		Type:   "http",
		Path:   "",
		Method: "POST",
		RawMatch: []rules.RawRule{
			{Type: "body.contains", Value: `"protocolVersion"`},
		},
	}

	matched, err := s.DoRequest(server.URL+"/mcp", req)
	require.NoError(t, err)
	assert.True(t, matched)
	assert.Equal(t, "/mcp", receivedPath, "empty path should preserve the target's path")
}

func TestNormalizeTarget_PreservesTrailingSlashOnPath(t *testing.T) {
	got := NormalizeTarget("https://example.com/mcp/")
	assert.Equal(t, "https://example.com/mcp/", got, "trailing slash on path should be preserved")
}

func TestScan_ReturnsAllMatches(t *testing.T) {
	// Create test server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"object":"list","data":[]}`))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name:        "specific-service",
			Category:    "LLM",
			Specificity: 75,
			Requests: []types.Request{
				{
					Path:   "/v1/models",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 200},
					},
				},
			},
		},
		{
			Name:        "generic-service",
			Category:    "generic",
			Specificity: 1,
			Requests: []types.Request{
				{
					Path:   "/v1/models",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 200},
					},
				},
			},
		},
	}

	results := s.Scan(server.URL, probes, false)

	require.Len(t, results, 2, "Scan should return all matching probes")
	// Results should be sorted by specificity (highest first)
	assert.Equal(t, "specific-service", results[0].Service)
	assert.Equal(t, 75, results[0].Specificity)
	assert.Equal(t, "generic-service", results[1].Service)
	assert.Equal(t, 1, results[1].Specificity)
}

func TestScan_SortsBySpecificity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`OK`))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{Name: "low", Specificity: 25, Requests: []types.Request{{Path: "/", RawMatch: []rules.RawRule{{Type: "status", Value: 200}}}}},
		{Name: "high", Specificity: 100, Requests: []types.Request{{Path: "/", RawMatch: []rules.RawRule{{Type: "status", Value: 200}}}}},
		{Name: "medium", Specificity: 50, Requests: []types.Request{{Path: "/", RawMatch: []rules.RawRule{{Type: "status", Value: 200}}}}},
		{Name: "generic", Specificity: 1, Requests: []types.Request{{Path: "/", RawMatch: []rules.RawRule{{Type: "status", Value: 200}}}}},
	}

	results := s.Scan(server.URL, probes, false)

	require.Len(t, results, 4)
	assert.Equal(t, "high", results[0].Service)

	assert.Equal(t, "medium", results[1].Service)
	assert.Equal(t, "low", results[2].Service)
	assert.Equal(t, "generic", results[3].Service)
}

func TestScan_NoMatch(t *testing.T) {
	// Create test server that doesn't match any probe
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("unknown service"))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name:     "OpenAI",
			Category: "LLM",
			Requests: []types.Request{
				{
					Path:   "/v1/chat/completions",
					Method: "POST",
					RawMatch: []rules.RawRule{
						{Type: "body.contains", Value: "openai"},
					},
				},
			},
		},
	}

	results := s.Scan(server.URL, probes, false)

	assert.Empty(t, results, "Scan should return empty slice when no match")
}

func TestScanAll(t *testing.T) {
	// Create two test servers
	server1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("openai response"))
	}))
	defer server1.Close()

	server2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("claude response"))
	}))
	defer server2.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	targets := []string{server1.URL, server2.URL}
	probes := []*types.Probe{
		{
			Name:     "OpenAI",
			Category: "LLM",
			Requests: []types.Request{
				{
					Path:   "/v1/chat/completions",
					Method: "POST",
					RawMatch: []rules.RawRule{
						{Type: "body.contains", Value: "openai"},
					},
				},
			},
		},
		{
			Name:     "Claude",
			Category: "LLM",
			Requests: []types.Request{
				{
					Path:   "/v1/messages",
					Method: "POST",
					RawMatch: []rules.RawRule{
						{Type: "body.contains", Value: "claude"},
					},
				},
			},
		},
	}

	results := s.ScanAll(targets, probes, false)

	require.Len(t, results, 2, "ScanAll should return 2 results")
}

func TestScanAll_SomeNoMatch(t *testing.T) {
	// Create servers - one matches, one doesn't
	server1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("openai response"))
	}))
	defer server1.Close()

	server2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("unknown service"))
	}))
	defer server2.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	targets := []string{server1.URL, server2.URL}
	probes := []*types.Probe{
		{
			Name:     "OpenAI",
			Category: "LLM",
			Requests: []types.Request{
				{
					Path:   "/v1/chat/completions",
					Method: "POST",
					RawMatch: []rules.RawRule{
						{Type: "body.contains", Value: "openai"},
					},
				},
			},
		},
	}

	results := s.ScanAll(targets, probes, false)

	require.Len(t, results, 1, "ScanAll should return 1 result")
	assert.Equal(t, "OpenAI", results[0].Service)
}

func TestDoRequest_WithBodyAndHeaders(t *testing.T) {
	// Create test server that echoes back request body and headers
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		contentType := r.Header.Get("Content-Type")
		auth := r.Header.Get("Authorization")

		response := fmt.Sprintf(`{"body":"%s","content_type":"%s","auth":"%s"}`,
			string(body), contentType, auth)
		w.WriteHeader(200)
		_, _ = w.Write([]byte(response))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	req := types.Request{
		Path:   "/test",
		Method: "POST",
		Body:   `{"test":"data"}`,
		Headers: map[string]string{
			"Content-Type":  "application/json",
			"Authorization": "Bearer token123",
		},
		RawMatch: []rules.RawRule{
			{Type: "status", Value: 200},
			{Type: "body.contains", Value: "test"},
		},
	}

	matched, err := s.DoRequest(server.URL, req)
	require.NoError(t, err)
	assert.True(t, matched)
}

func TestScanWithModels(t *testing.T) {
	tests := []struct {
		name              string
		fingerprint       string
		modelsResponse    string
		modelsStatus      int
		expectModels      []string
		expectModelsError bool
	}{
		{
			name:              "successful models extraction",
			fingerprint:       `{"models":[{"name":"llama3.2:1b"}]}`,
			modelsResponse:    `{"models":[{"name":"llama3.2:1b"}]}`,
			modelsStatus:      http.StatusOK,
			expectModels:      []string{"llama3.2:1b"},
			expectModelsError: false,
		},
		{
			name:              "models fetch fails",
			fingerprint:       `{"models":[]}`,
			modelsResponse:    "",
			modelsStatus:      http.StatusUnauthorized,
			expectModels:      nil,
			expectModelsError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/tags":
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(tt.fingerprint))
				case "/api/models":
					w.WriteHeader(tt.modelsStatus)
					if tt.modelsResponse != "" {
						_, _ = w.Write([]byte(tt.modelsResponse))
					}
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			scanner := NewScanner(WithTimeout(5 * time.Second))
			probes := []*types.Probe{
				{
					Name:     "ollama",
					Category: "self-hosted",
					Requests: []types.Request{
						{
							Type:   "http",
							Path:   "/api/tags",
							Method: "GET",
							RawMatch: []rules.RawRule{
								{Type: "status", Value: 200},
							},
						},
					},
					Models: &types.ModelsConfig{
						Path:    "/api/models",
						Method:  "GET",
						Extract: ".models[].name",
					},
				},
			}

			results := scanner.Scan(server.URL, probes, false)
			require.Len(t, results, 1, "expected 1 result")

			assert.Equal(t, "ollama", results[0].Service)
			assert.Equal(t, tt.expectModels, results[0].Models)

			// A failed model listing never sets Error: the match still stands.
			assert.Empty(t, results[0].Error, "model-listing failure must not set error")
			if tt.expectModelsError {
				assert.Contains(t, results[0].ModelsError, "401", "expected models_error")
			} else {
				assert.Empty(t, results[0].ModelsError, "expected no models_error")
			}
		})
	}
}

func TestScanWithoutModelsConfig(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`OK`))
	}))
	defer server.Close()

	scanner := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name:     "test-service",
			Category: "test",
			Requests: []types.Request{
				{
					Type:   "http",
					Path:   "/health",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 200},
					},
				},
			},
			// No Models config
		},
	}

	results := scanner.Scan(server.URL, probes, false)
	require.Len(t, results, 1)

	assert.Equal(t, "test-service", results[0].Service)
	assert.Empty(t, results[0].Models)
	assert.Empty(t, results[0].Error)
}

func TestFetchModels(t *testing.T) {
	tests := []struct {
		name           string
		serverResponse string
		serverStatus   int
		config         *types.ModelsConfig
		expected       []string
		wantErr        bool
	}{
		{
			name:           "successful fetch",
			serverResponse: `{"data":[{"id":"gpt-4"},{"id":"gpt-3.5-turbo"}]}`,
			serverStatus:   http.StatusOK,
			config: &types.ModelsConfig{
				Path:    "/v1/models",
				Method:  "GET",
				Extract: ".data[].id",
			},
			expected: []string{"gpt-4", "gpt-3.5-turbo"},
		},
		{
			name:           "default GET method",
			serverResponse: `{"models":[{"name":"llama"}]}`,
			serverStatus:   http.StatusOK,
			config: &types.ModelsConfig{
				Path:    "/api/tags",
				Extract: ".models[].name",
			},
			expected: []string{"llama"},
		},
		{
			name:         "unauthorized error",
			serverStatus: http.StatusUnauthorized,
			config: &types.ModelsConfig{
				Path:    "/v1/models",
				Extract: ".data[].id",
			},
			wantErr: true,
		},
		{
			name:         "not found error",
			serverStatus: http.StatusNotFound,
			config: &types.ModelsConfig{
				Path:    "/v1/models",
				Extract: ".data[].id",
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.serverStatus)
				if tt.serverResponse != "" {
					_, _ = w.Write([]byte(tt.serverResponse))
				}
			}))
			defer server.Close()

			scanner := NewScanner(WithTimeout(5 * time.Second))
			models, err := scanner.fetchModels(server.URL, tt.config)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, models)
		})
	}
}

func TestFetchModelsWithHeaders(t *testing.T) {
	var receivedAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":[{"id":"model-1"}]}`))
	}))
	defer server.Close()

	scanner := NewScanner(WithTimeout(5 * time.Second))
	cfg := &types.ModelsConfig{
		Path:    "/v1/models",
		Method:  "GET",
		Headers: map[string]string{"Authorization": "Bearer test-token"},
		Extract: ".data[].id",
	}

	_, err := scanner.fetchModels(server.URL, cfg)
	require.NoError(t, err)
	assert.Equal(t, "Bearer test-token", receivedAuth)
}

func TestExtractModels(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		expr     string
		expected []string
		wantErr  bool
	}{
		{
			name:     "OpenAI format",
			body:     `{"data":[{"id":"gpt-4"},{"id":"gpt-3.5-turbo"}]}`,
			expr:     ".data[].id",
			expected: []string{"gpt-4", "gpt-3.5-turbo"},
		},
		{
			name:     "Ollama format",
			body:     `{"models":[{"name":"llama3.2:1b"},{"name":"mistral:7b"}]}`,
			expr:     ".models[].name",
			expected: []string{"llama3.2:1b", "mistral:7b"},
		},
		{
			name:     "simple array",
			body:     `["model-a","model-b"]`,
			expr:     ".[]",
			expected: []string{"model-a", "model-b"},
		},
		{
			name:     "empty result",
			body:     `{"data":[]}`,
			expr:     ".data[].id",
			expected: []string{},
		},
		{
			name:    "invalid JSON",
			body:    `not json`,
			expr:    ".data[].id",
			wantErr: true,
		},
		{
			name:    "invalid jq expression",
			body:    `{"data":[]}`,
			expr:    ".[invalid",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			models, err := extractModels([]byte(tt.body), tt.expr)

			if tt.wantErr {
				assert.Error(t, err, "expected error")
				return
			}

			require.NoError(t, err, "unexpected error")
			assert.Equal(t, tt.expected, models)
		})
	}
}

func TestNormalizeTarget(t *testing.T) {
	tests := []struct {
		name   string
		target string
		want   string
	}{
		{
			name:   "already normalized",
			target: "https://example.com",
			want:   "https://example.com",
		},
		{
			name:   "trailing slash",
			target: "https://example.com/",
			want:   "https://example.com",
		},
		{
			name:   "multiple trailing slashes",
			target: "https://example.com///",
			want:   "https://example.com",
		},
		{
			name:   "trailing slash with path preserved",
			target: "https://example.com/api/v1/",
			want:   "https://example.com/api/v1/",
		},
		{
			name:   "leading whitespace",
			target: "  https://example.com",
			want:   "https://example.com",
		},
		{
			name:   "trailing whitespace",
			target: "https://example.com  ",
			want:   "https://example.com",
		},
		{
			name:   "whitespace and trailing slash",
			target: "  https://example.com/  ",
			want:   "https://example.com",
		},
		{
			name:   "http scheme preserved",
			target: "http://example.com/",
			want:   "http://example.com",
		},
		{
			name:   "no scheme adds https",
			target: "example.com",
			want:   "https://example.com",
		},
		{
			name:   "no scheme with port",
			target: "example.com:8080",
			want:   "https://example.com:8080",
		},
		{
			name:   "no scheme with path and trailing slash preserved",
			target: "example.com/api/",
			want:   "https://example.com/api/",
		},
		{
			name:   "empty string",
			target: "",
			want:   "",
		},
		{
			name:   "whitespace only",
			target: "   ",
			want:   "",
		},
		{
			name:   "with port",
			target: "https://example.com:11434/",
			want:   "https://example.com:11434",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NormalizeTarget(tt.target)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNormalizeTargets(t *testing.T) {
	tests := []struct {
		name    string
		targets []string
		want    []string
	}{
		{
			name:    "mixed normalization needs",
			targets: []string{"https://a.com/", "  https://b.com  ", "c.com"},
			want:    []string{"https://a.com", "https://b.com", "https://c.com"},
		},
		{
			name:    "filters empty entries",
			targets: []string{"https://a.com", "", "  ", "https://b.com"},
			want:    []string{"https://a.com", "https://b.com"},
		},
		{
			name:    "empty input",
			targets: []string{},
			want:    nil,
		},
		{
			name:    "all empty entries",
			targets: []string{"", "  ", ""},
			want:    nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NormalizeTargets(tt.targets)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestExtractPort(t *testing.T) {
	tests := []struct {
		name   string
		target string
		want   int
	}{
		{
			name:   "explicit port",
			target: "http://example.com:8080",
			want:   8080,
		},
		{
			name:   "https explicit port",
			target: "https://example.com:9443",
			want:   9443,
		},
		{
			name:   "http default port",
			target: "http://example.com",
			want:   80,
		},
		{
			name:   "https default port",
			target: "https://example.com",
			want:   443,
		},
		{
			name:   "http with path",
			target: "http://example.com/api/v1",
			want:   80,
		},
		{
			name:   "https with path and port",
			target: "https://example.com:8443/api",
			want:   8443,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractPort(tt.target)
			assert.Equal(t, tt.want, got)
		})
	}
}

// ============================================================================
// Singleflight and Caching Tests
// ============================================================================

func TestSingleflightDeduplication(t *testing.T) {
	requestCount := atomic.Int32{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount.Add(1)
		time.Sleep(100 * time.Millisecond) // Simulate latency
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"object":"list","data":[]}`))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))

	// Simulate multiple goroutines hitting the same endpoint concurrently
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _ = s.doHTTPRequest(server.URL, "GET", "/v1/models", "", nil)
		}()
	}
	wg.Wait()

	assert.Equal(t, int32(1), requestCount.Load(), "concurrent requests to same URL should be deduplicated")
}

func TestCachePersistsAcrossCalls(t *testing.T) {
	requestCount := atomic.Int32{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount.Add(1)
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))

	// First call
	_, _, _ = s.doHTTPRequest(server.URL, "GET", "/v1/models", "", nil)
	// Second call (should hit cache)
	_, _, _ = s.doHTTPRequest(server.URL, "GET", "/v1/models", "", nil)

	assert.Equal(t, int32(1), requestCount.Load(), "second call should use cache")
}

func TestDifferentURLsNotDeduplicated(t *testing.T) {
	requestCount := atomic.Int32{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount.Add(1)
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))

	// Different paths = different cache keys
	_, _, _ = s.doHTTPRequest(server.URL, "GET", "/v1/models", "", nil)
	_, _, _ = s.doHTTPRequest(server.URL, "GET", "/v1/chat", "", nil)

	assert.Equal(t, int32(2), requestCount.Load(), "different URLs should not be deduplicated")
}

func TestConcurrentProbeExecution(t *testing.T) {
	var requestTimes []time.Time
	var mu sync.Mutex

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requestTimes = append(requestTimes, time.Now())
		mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	// 5 probes hitting different endpoints
	probes := make([]*types.Probe, 5)
	for i := 0; i < 5; i++ {
		probes[i] = &types.Probe{
			Name:        fmt.Sprintf("probe-%d", i),
			Specificity: 50,
			Requests: []types.Request{{
				Path:     fmt.Sprintf("/endpoint-%d", i),
				Method:   "GET",
				RawMatch: []rules.RawRule{{Type: "status", Value: 200}},
			}},
		}
	}

	s := NewScanner(WithTimeout(5 * time.Second))
	start := time.Now()
	s.Scan(server.URL, probes, false)
	elapsed := time.Since(start)

	// With concurrency, 5 requests @ 50ms each should take ~50-100ms, not 250ms
	assert.Less(t, elapsed, 200*time.Millisecond, "probes should run concurrently")
}

func TestConcurrencyLimit(t *testing.T) {
	var concurrentCount atomic.Int32
	var maxConcurrent atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := concurrentCount.Add(1)
		for {
			old := maxConcurrent.Load()
			if current <= old || maxConcurrent.CompareAndSwap(old, current) {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
		concurrentCount.Add(-1)
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	// Create more probes than the concurrency limit
	probes := make([]*types.Probe, 20)
	for i := 0; i < 20; i++ {
		probes[i] = &types.Probe{
			Name:        fmt.Sprintf("probe-%d", i),
			Specificity: 50,
			Requests: []types.Request{{
				Path:     fmt.Sprintf("/endpoint-%d", i),
				Method:   "GET",
				RawMatch: []rules.RawRule{{Type: "status", Value: 200}},
			}},
		}
	}

	// Set concurrency limit to 5
	s := NewScanner(WithTimeout(5*time.Second), WithConcurrency(5))
	s.Scan(server.URL, probes, false)

	assert.LessOrEqual(t, maxConcurrent.Load(), int32(5), "should not exceed concurrency limit")
}

func TestCacheKeyIncludesMethod(t *testing.T) {
	requestCount := atomic.Int32{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount.Add(1)
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))

	// Same URL, different methods = different cache keys
	_, _, _ = s.doHTTPRequest(server.URL, "GET", "/v1/models", "", nil)
	_, _, _ = s.doHTTPRequest(server.URL, "POST", "/v1/models", "", nil)

	assert.Equal(t, int32(2), requestCount.Load(), "different methods should not be cached together")
}

func TestCacheKeyIncludesBody(t *testing.T) {
	requestCount := atomic.Int32{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount.Add(1)
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))

	// Same URL and method, different body = different cache keys
	_, _, _ = s.doHTTPRequest(server.URL, "POST", "/v1/chat", `{"a":1}`, nil)
	_, _, _ = s.doHTTPRequest(server.URL, "POST", "/v1/chat", `{"b":2}`, nil)

	assert.Equal(t, int32(2), requestCount.Load(), "different bodies should not be cached together")
}

// ============================================================================
// Require All Tests
// ============================================================================

func TestScan_RequireAll_AllMatch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Server", "uvicorn")
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"object":"list","data":[]}`))
		case "/tokenize":
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"tokens":[1,2,3]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name:    "test-all",
			Require: "all",
			Requests: []types.Request{
				{
					Path:     "/v1/models",
					Method:   "GET",
					RawMatch: []rules.RawRule{{Type: "status", Value: 200}},
				},
				{
					Path:     "/tokenize",
					Method:   "GET",
					RawMatch: []rules.RawRule{{Type: "status", Value: 200}},
				},
			},
		},
	}

	results := s.Scan(server.URL, probes, false)

	require.Len(t, results, 1, "should match when all requests succeed")
	assert.Equal(t, "test-all", results[0].Service)
	assert.Equal(t, "/v1/models", results[0].MatchedRequest) // First request path
}

func TestScan_RequireAll_SomeFail(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"object":"list","data":[]}`))
		case "/tokenize":
			w.WriteHeader(404) // This one fails
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name:    "test-all",
			Require: "all",
			Requests: []types.Request{
				{
					Path:     "/v1/models",
					Method:   "GET",
					RawMatch: []rules.RawRule{{Type: "status", Value: 200}},
				},
				{
					Path:     "/tokenize",
					Method:   "GET",
					RawMatch: []rules.RawRule{{Type: "status", Value: 200}},
				},
			},
		},
	}

	results := s.Scan(server.URL, probes, false)

	assert.Empty(t, results, "should not match when any request fails")
}

func TestScan_RequireAny_Default(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.WriteHeader(404)
		case "/tokenize":
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"tokens":[1,2,3]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name: "test-any", // No require field = default "any"
			Requests: []types.Request{
				{
					Path:     "/v1/models",
					Method:   "GET",
					RawMatch: []rules.RawRule{{Type: "status", Value: 200}},
				},
				{
					Path:     "/tokenize",
					Method:   "GET",
					RawMatch: []rules.RawRule{{Type: "status", Value: 200}},
				},
			},
		},
	}

	results := s.Scan(server.URL, probes, false)

	require.Len(t, results, 1, "should match when any request succeeds")
	assert.Equal(t, "test-any", results[0].Service)
	assert.Equal(t, "/tokenize", results[0].MatchedRequest) // Second request matched
}

func TestScan_RequireAll_EmptyRequests(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name:     "test-empty",
			Require:  "all",
			Requests: []types.Request{}, // Empty
		},
	}

	results := s.Scan(server.URL, probes, false)

	assert.Empty(t, results, "should not match with empty requests")
}

func TestProbe_RequiresAll(t *testing.T) {
	tests := []struct {
		require  string
		expected bool
	}{
		{"all", true},
		{"ALL", true},
		{"All", true},
		{"any", false},
		{"ANY", false},
		{"", false},
		{"invalid", false},
	}

	for _, tt := range tests {
		t.Run(tt.require, func(t *testing.T) {
			p := types.Probe{Require: tt.require}
			assert.Equal(t, tt.expected, p.RequiresAll())
		})
	}
}

// ============================================================================
// TLS Configuration Tests
// ============================================================================

func TestNewScanner_NilTLSConfig(t *testing.T) {
	s := NewScanner(WithTimeout(5 * time.Second))

	require.NotNil(t, s.client, "client should not be nil")

	// When tlsConfig is nil, client.Transport should be nil (uses default)
	assert.Nil(t, s.client.Transport, "Transport should be nil when tlsConfig is nil")
}

func TestNewScanner_WithTLSConfig(t *testing.T) {
	tlsConfig := &tls.Config{
		InsecureSkipVerify: true,
	}

	s := NewScanner(WithTimeout(5*time.Second), WithTLSConfig(tlsConfig))

	require.NotNil(t, s.client, "client should not be nil")
	require.NotNil(t, s.client.Transport, "Transport should be set when tlsConfig provided")

	// Verify it's an http.Transport with the TLS config
	transport, ok := s.client.Transport.(*http.Transport)
	require.True(t, ok, "Transport should be *http.Transport")
	require.NotNil(t, transport.TLSClientConfig, "TLSClientConfig should be set")
	assert.True(t, transport.TLSClientConfig.InsecureSkipVerify, "InsecureSkipVerify should match")
}

func TestWithHeaders_AppliedToRequests(t *testing.T) {
	var receivedHeaders http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeaders = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	s := NewScanner(
		WithTimeout(5*time.Second),
		WithHeaders(map[string]string{
			"Authorization": "Bearer test-token",
			"X-Api-Key":     "abc123",
		}),
	)

	req := types.Request{
		Path:   "/test",
		Method: "GET",
		RawMatch: []rules.RawRule{
			{Type: "status", Value: 200},
		},
	}

	_, err := s.DoRequest(server.URL, req)
	require.NoError(t, err)
	assert.Equal(t, "Bearer test-token", receivedHeaders.Get("Authorization"))
	assert.Equal(t, "abc123", receivedHeaders.Get("X-Api-Key"))
}

func TestWithHeaders_ProbeHeadersOverrideGlobal(t *testing.T) {
	var receivedHeaders http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeaders = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	s := NewScanner(
		WithTimeout(5*time.Second),
		WithHeaders(map[string]string{
			"Authorization": "Bearer global-token",
			"X-Global":      "global-value",
		}),
	)

	req := types.Request{
		Path:   "/test",
		Method: "GET",
		Headers: map[string]string{
			"Authorization": "Bearer probe-token",
		},
		RawMatch: []rules.RawRule{
			{Type: "status", Value: 200},
		},
	}

	_, err := s.DoRequest(server.URL, req)
	require.NoError(t, err)
	assert.Equal(t, "Bearer probe-token", receivedHeaders.Get("Authorization"), "probe header should override global")
	assert.Equal(t, "global-value", receivedHeaders.Get("X-Global"), "non-overridden global header should persist")
}

func TestWithHeaders_NilHeaders(t *testing.T) {
	s := NewScanner(WithTimeout(5*time.Second), WithHeaders(nil))
	assert.Nil(t, s.headers)
}

func TestNewScanner_DefaultMaxResponseSize(t *testing.T) {
	s := NewScanner(WithTimeout(5*time.Second), WithMaxResponseSize(0))

	assert.Equal(t, int64(10*1024*1024), s.maxResponseSize, "maxResponseSize should default to 10MB when 0 is passed")
}

func TestScan_GlobalHeadersPropagateToRequests(t *testing.T) {
	var receivedHeaders http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedHeaders = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	s := NewScanner(
		WithTimeout(5*time.Second),
		WithHeaders(map[string]string{
			"Authorization": "Bearer scan-token",
		}),
	)

	probes := []*types.Probe{
		{
			Name:     "test-probe",
			Category: "test",
			Requests: []types.Request{
				{
					Path:   "/test",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 200},
					},
				},
			},
		},
	}

	results := s.Scan(server.URL, probes, false)
	require.Len(t, results, 1)
	assert.Equal(t, "Bearer scan-token", receivedHeaders.Get("Authorization"))
}

func TestWithHeaders_EmptyMap(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	s := NewScanner(
		WithTimeout(5*time.Second),
		WithHeaders(map[string]string{}),
	)

	req := types.Request{
		Path:   "/test",
		Method: "GET",
		RawMatch: []rules.RawRule{
			{Type: "status", Value: 200},
		},
	}

	matched, err := s.DoRequest(server.URL, req)
	require.NoError(t, err)
	assert.True(t, matched)
}

func TestScan_GlobalHeadersSentToModelsEndpoint(t *testing.T) {
	var modelsReceivedAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/models" {
			modelsReceivedAuth = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"models":[{"name":"test-model"}]}`))
			return
		}
		// Fingerprint endpoint
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	s := NewScanner(
		WithTimeout(5*time.Second),
		WithHeaders(map[string]string{
			"Authorization": "Bearer models-token",
		}),
	)

	probes := []*types.Probe{
		{
			Name:     "test-probe",
			Category: "test",
			Requests: []types.Request{
				{
					Path:   "/test",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 200},
					},
				},
			},
			Models: &types.ModelsConfig{
				Path:    "/api/models",
				Method:  "GET",
				Extract: ".models[].name",
			},
		},
	}

	results := s.Scan(server.URL, probes, false)
	require.Len(t, results, 1)
	assert.Equal(t, []string{"test-model"}, results[0].Models)
	assert.Equal(t, "Bearer models-token", modelsReceivedAuth, "global headers should be sent to models endpoint")
}

func TestResponseSizeTruncation(t *testing.T) {
	// Create server that returns body larger than maxResponseSize
	largeBody := make([]byte, 1024)
	for i := range largeBody {
		largeBody[i] = 'A'
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(largeBody)
	}))
	defer server.Close()

	// Set maxResponseSize to only 512 bytes
	s := NewScanner(WithTimeout(5*time.Second), WithMaxResponseSize(512))

	_, body, err := s.doHTTPRequest(server.URL, "GET", "/", "", nil)
	require.NoError(t, err)

	// Body should be truncated to maxResponseSize
	assert.Equal(t, 512, len(body), "response body should be truncated at size limit")
}

// ============================================================================
// Auth Required Signal Tests
// ============================================================================

func TestScan_AuthRequired_401(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name:        "auth-test",
			Category:    "llm",
			Specificity: 50,
			Requests: []types.Request{
				{
					Path:   "/v1/models",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 401},
						{Type: "body.contains", Value: `"error"`},
					},
				},
			},
		},
	}

	results := s.Scan(server.URL, probes, false)

	require.Len(t, results, 1)
	assert.True(t, results[0].AuthRequired, "401 match should set AuthRequired")
}

func TestScan_AuthRequired_403(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"forbidden"}`))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name:        "auth-test",
			Category:    "llm",
			Specificity: 50,
			Requests: []types.Request{
				{
					Path:   "/v1/models",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 403},
						{Type: "body.contains", Value: `"error"`},
					},
				},
			},
		},
	}

	results := s.Scan(server.URL, probes, false)

	require.Len(t, results, 1)
	assert.True(t, results[0].AuthRequired, "403 match should set AuthRequired")
}

func TestScan_AuthNotRequired_200(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"object":"list","data":[]}`))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name:        "open-test",
			Category:    "llm",
			Specificity: 50,
			Requests: []types.Request{
				{
					Path:   "/v1/models",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 200},
						{Type: "body.contains", Value: `"data"`},
					},
				},
			},
		},
	}

	results := s.Scan(server.URL, probes, false)

	require.Len(t, results, 1)
	assert.False(t, results[0].AuthRequired, "200 match should not set AuthRequired")
}

func TestScan_AuthRequired_FallsThrough(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"gpt-4"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name:        "fallthrough-test",
			Category:    "llm",
			Specificity: 50,
			Requests: []types.Request{
				{
					Path:   "/v1/models",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 401},
					},
				},
				{
					Path:   "/v1/models",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 200},
						{Type: "body.contains", Value: `"data"`},
					},
				},
			},
		},
	}

	results := s.Scan(server.URL, probes, false)

	require.Len(t, results, 1)
	assert.False(t, results[0].AuthRequired, "should not be auth-required when 200 request matched")
}

func TestScan_AuthRequired_JSONL_Output(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name:        "jsonl-auth-test",
			Category:    "llm",
			Specificity: 50,
			Requests: []types.Request{
				{
					Path:   "/v1/models",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 401},
						{Type: "body.contains", Value: `"error"`},
					},
				},
			},
		},
	}

	results := s.Scan(server.URL, probes, false)
	require.Len(t, results, 1)

	encoded, err := json.Marshal(results[0])
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"auth_required":true`)
}

func TestScan_AuthNotRequired_JSONL_Output(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`ok`))
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name:        "jsonl-open-test",
			Category:    "llm",
			Specificity: 50,
			Requests: []types.Request{
				{
					Path:   "/health",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 200},
					},
				},
			},
		},
	}

	results := s.Scan(server.URL, probes, false)
	require.Len(t, results, 1)

	encoded, err := json.Marshal(results[0])
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"auth_required":false`)
}

func TestScan_RequireAll_AuthRequired(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
		case "/v1/chat/completions":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name:        "require-all-auth",
			Category:    "llm",
			Specificity: 75,
			Require:     "all",
			Requests: []types.Request{
				{
					Path:   "/v1/models",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 401},
						{Type: "body.contains", Value: `"error"`},
					},
				},
				{
					Path:   "/v1/chat/completions",
					Method: "POST",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 401},
						{Type: "body.contains", Value: `"error"`},
					},
				},
			},
		},
	}

	results := s.Scan(server.URL, probes, false)

	require.Len(t, results, 1)
	assert.True(t, results[0].AuthRequired, "require-all with 401 first request should set AuthRequired")
}

func TestScan_RequireAll_AuthRequired_LaterRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<html><meta content="flowiseai.com">FlowiseAI</meta></html>`))
		case "/api/v1/chatflows":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"Unauthorized Access"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	s := NewScanner(WithTimeout(5 * time.Second))
	probes := []*types.Probe{
		{
			Name:        "flowise-pattern",
			Category:    "rag-orchestration",
			Specificity: 90,
			Require:     "all",
			Requests: []types.Request{
				{
					Path:   "/",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 200},
						{Type: "body.contains", Value: "flowiseai.com"},
					},
				},
				{
					Path:   "/api/v1/chatflows",
					Method: "GET",
					RawMatch: []rules.RawRule{
						{Type: "status", Value: 401},
						{Type: "body.contains", Value: `"Unauthorized Access"`},
					},
				},
			},
		},
	}

	results := s.Scan(server.URL, probes, false)

	require.Len(t, results, 1)
	assert.True(t, results[0].AuthRequired, "require-all should detect auth from later 401 request even when first request is 200")
	assert.Equal(t, "/", results[0].MatchedRequest, "matched request should still be the first request")
}
