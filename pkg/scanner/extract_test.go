package scanner

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestExtractFromBody(t *testing.T) {
	const versionExpr = `.result.protocolVersion // .result.supportedVersions[0]`
	versionExtract := map[string]string{"protocol_version": versionExpr}

	const initJSON = `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","serverInfo":{"name":"test","version":"1.0"}}}`

	tests := []struct {
		name     string
		body     string
		extracts map[string]string
		want     map[string]string
	}{
		{
			name:     "discover response (V1)",
			body:     `{"jsonrpc":"2.0","id":1,"result":{"supportedVersions":["2026-07-28"],"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"test","version":"1.0"}}}}`,
			extracts: versionExtract,
			want:     map[string]string{"protocol_version": "2026-07-28"},
		},
		{
			name:     "initialize response (V3/V1b)",
			body:     initJSON,
			extracts: versionExtract,
			want:     map[string]string{"protocol_version": "2025-06-18"},
		},
		{
			name:     "SSE-wrapped response",
			body:     "event: message\ndata: " + initJSON + "\n\n",
			extracts: versionExtract,
			want:     map[string]string{"protocol_version": "2025-06-18"},
		},
		{
			name:     "SSE response split across data lines",
			body:     "data: {\"jsonrpc\":\"2.0\",\"id\":1,\ndata: \"result\":{\"protocolVersion\":\"2025-06-18\"}}\n\n",
			extracts: versionExtract,
			want:     map[string]string{"protocol_version": "2025-06-18"},
		},
		{
			name:     "SSE notification before response",
			body:     "data: {\"jsonrpc\":\"2.0\",\"method\":\"progress\"}\n\ndata: " + initJSON + "\n\n",
			extracts: versionExtract,
			want:     map[string]string{"protocol_version": "2025-06-18"},
		},
		{
			name:     "SSE response larger than 64 KiB",
			body:     "data: {\"result\":{\"protocolVersion\":\"2025-06-18\",\"description\":\"" + strings.Repeat("x", 64<<10) + "\"}}\n\n",
			extracts: versionExtract,
			want:     map[string]string{"protocol_version": "2025-06-18"},
		},
		{
			name:     "empty body (OAuth 401)",
			body:     "",
			extracts: versionExtract,
			want:     nil,
		},
		{
			name:     "invalid JSON",
			body:     "not json",
			extracts: versionExtract,
			want:     nil,
		},
		{
			name: "multiple extractions",
			body: initJSON,
			extracts: map[string]string{
				"protocol_version": ".result.protocolVersion",
				"server_name":      ".result.serverInfo.name",
			},
			want: map[string]string{"protocol_version": "2025-06-18", "server_name": "test"},
		},
		{
			name: "partial match",
			body: initJSON,
			extracts: map[string]string{
				"protocol_version": ".result.protocolVersion",
				"missing":          ".result.nope",
			},
			want: map[string]string{"protocol_version": "2025-06-18"},
		},
		{
			name:     "non-string result omitted",
			body:     `{"result":{"count":3}}`,
			extracts: map[string]string{"count": ".result.count"},
			want:     nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, extractFromBody([]byte(tt.body), tt.extracts))
		})
	}
}

func TestSanitizeMetadataValue(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"clean passes through", "2025-06-18", "2025-06-18"},
		{"control chars stripped", "hello\x00world", "helloworld"},
		{"DEL stripped", "a\x7fb", "ab"},
		{"ANSI stripped", "hello\x1b[31mred\x1b[0m", "hellored"},
		{"truncated to 256", strings.Repeat("a", 300), strings.Repeat("a", 256)},
		{"truncated at a UTF-8 boundary", strings.Repeat("a", 253) + "ééa", strings.Repeat("a", 253) + "é"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, sanitizeMetadataValue(tt.in))
		})
	}
}

func TestExtractFromBody_SanitizesHostileValue(t *testing.T) {
	body := []byte(`{"v":"1.0\u001b[31m-evil\u001b[0m\u0000"}`)
	got := extractFromBody(body, map[string]string{"version": ".v"})
	assert.Equal(t, map[string]string{"version": "1.0-evil"}, got)
}
