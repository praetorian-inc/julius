package output

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/praetorian-inc/julius/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewTableWriter(t *testing.T) {
	buf := &bytes.Buffer{}
	writer := NewTableWriter(buf)

	require.NotNil(t, writer, "NewTableWriter should not return nil")
}

func TestTableWriter_WriteEmptyResults(t *testing.T) {
	buf := &bytes.Buffer{}
	writer := NewTableWriter(buf)

	err := writer.Write([]types.Result{})
	require.NoError(t, err, "Write should not fail")

	output := buf.String()
	assert.Contains(t, output, "No matches found")
}

func TestTableWriter_WriteSingleResult(t *testing.T) {
	buf := &bytes.Buffer{}
	writer := NewTableWriter(buf)

	results := []types.Result{
		{
			Target:         "https://api.openai.com",
			Service:        "OpenAI API",
			MatchedRequest: "openai-completion",
			Category:       "llm",
			Specificity:    75,
		},
	}

	err := writer.Write(results)
	require.NoError(t, err, "Write should not fail")

	output := buf.String()
	assert.Contains(t, output, "TARGET")
	assert.Contains(t, output, "SERVICE")
	assert.Contains(t, output, "SPECIFICITY")
	assert.Contains(t, output, "AUTH")

	assert.Contains(t, output, "https://api.openai.com")
	assert.Contains(t, output, "OpenAI API")
	assert.Contains(t, output, "75")
	assert.Contains(t, output, "open")
}

func TestTableWriter_WriteMultipleResults(t *testing.T) {
	buf := &bytes.Buffer{}
	writer := NewTableWriter(buf)

	results := []types.Result{
		{
			Target:         "https://api.openai.com",
			Service:        "OpenAI API",
			MatchedRequest: "openai-completion",
			Category:       "llm",
			Specificity:    75,
		},
		{
			Target:         "https://api.anthropic.com",
			Service:        "Anthropic API",
			MatchedRequest: "anthropic-messages",
			Category:       "llm",
			Specificity:    75,
		},
	}

	err := writer.Write(results)
	require.NoError(t, err, "Write should not fail")

	output := buf.String()
	assert.Contains(t, output, "OpenAI API")
	assert.Contains(t, output, "Anthropic API")
}

func TestNewJSONWriter(t *testing.T) {
	buf := &bytes.Buffer{}
	writer := NewJSONWriter(buf)

	require.NotNil(t, writer, "NewJSONWriter should not return nil")
}

func TestJSONWriter_WriteEmptyResults(t *testing.T) {
	buf := &bytes.Buffer{}
	writer := NewJSONWriter(buf)

	err := writer.Write([]types.Result{})
	require.NoError(t, err, "Write should not fail")

	output := buf.String()
	var results []types.Result
	require.NoError(t, json.Unmarshal([]byte(output), &results), "Output should be valid JSON")

	assert.Empty(t, results, "Should return empty array")
	assert.Contains(t, output, "\n", "JSON should be indented")
}

func TestJSONWriter_WriteSingleResult(t *testing.T) {
	buf := &bytes.Buffer{}
	writer := NewJSONWriter(buf)

	results := []types.Result{
		{
			Target:         "https://api.openai.com",
			Service:        "OpenAI API",
			MatchedRequest: "openai-completion",
			Category:       "llm",
			Specificity:    75,
		},
	}

	err := writer.Write(results)
	require.NoError(t, err, "Write should not fail")

	output := buf.String()
	var parsed []types.Result
	require.NoError(t, json.Unmarshal([]byte(output), &parsed), "Output should be valid JSON")

	require.Len(t, parsed, 1, "Should return 1 result")
	assert.Equal(t, "https://api.openai.com", parsed[0].Target)
	assert.Equal(t, "OpenAI API", parsed[0].Service)
}

func TestJSONWriter_WriteMultipleResults(t *testing.T) {
	buf := &bytes.Buffer{}
	writer := NewJSONWriter(buf)

	results := []types.Result{
		{
			Target:         "https://api.openai.com",
			Service:        "OpenAI API",
			MatchedRequest: "openai-completion",
			Category:       "llm",
			Specificity:    75,
		},
		{
			Target:         "https://api.anthropic.com",
			Service:        "Anthropic API",
			MatchedRequest: "anthropic-messages",
			Category:       "llm",
			Specificity:    75,
		},
	}

	err := writer.Write(results)
	require.NoError(t, err, "Write should not fail")

	output := buf.String()
	var parsed []types.Result
	require.NoError(t, json.Unmarshal([]byte(output), &parsed), "Output should be valid JSON")

	require.Len(t, parsed, 2, "Should return 2 results")
	assert.Equal(t, "OpenAI API", parsed[0].Service)
	assert.Equal(t, "Anthropic API", parsed[1].Service)
}

func TestNewWriter_Table(t *testing.T) {
	buf := &bytes.Buffer{}
	writer, err := NewWriter("table", buf)

	require.NoError(t, err, "NewWriter should not fail")
	require.NotNil(t, writer, "NewWriter should not return nil")

	results := []types.Result{
		{
			Target:  "https://api.openai.com",
			Service: "OpenAI API",
		},
	}

	err = writer.Write(results)
	require.NoError(t, err, "Write should not fail")

	output := buf.String()
	assert.Contains(t, output, "TARGET", "Output should be in table format")
}

func TestNewWriter_JSON(t *testing.T) {
	buf := &bytes.Buffer{}
	writer, err := NewWriter("json", buf)
	require.NoError(t, err, "NewWriter should not fail")

	require.NotNil(t, writer, "NewWriter should not return nil")

	results := []types.Result{
		{
			Target:  "https://test.com",
			Service: "Test",
		},
	}

	err = writer.Write(results)
	require.NoError(t, err, "Write should not fail")
}

func TestNewWriter_UnknownFormat(t *testing.T) {
	_, err := NewWriter("xml", &bytes.Buffer{})
	assert.Error(t, err, "Should error for unknown format")
	assert.Contains(t, err.Error(), "unknown format")
}

func TestNewJSONLWriter(t *testing.T) {
	buf := &bytes.Buffer{}
	writer := NewJSONLWriter(buf)

	require.NotNil(t, writer, "NewJSONLWriter should not return nil")
}

func TestJSONLWriter_WriteEmptyResults(t *testing.T) {
	buf := &bytes.Buffer{}
	writer := NewJSONLWriter(buf)

	err := writer.Write([]types.Result{})
	require.NoError(t, err, "Write should not fail")

	output := buf.String()
	assert.Empty(t, output, "Should return empty output for empty results")
}

func TestJSONLWriter_WriteSingleResult(t *testing.T) {
	buf := &bytes.Buffer{}
	writer := NewJSONLWriter(buf)

	results := []types.Result{
		{
			Target:         "https://api.openai.com",
			Service:        "OpenAI API",
			MatchedRequest: "openai-completion",
			Category:       "llm",
			Specificity:    75,
		},
	}

	err := writer.Write(results)
	require.NoError(t, err, "Write should not fail")

	output := buf.String()
	lines := strings.Split(strings.TrimSpace(output), "\n")
	require.Len(t, lines, 1, "Should have 1 line")

	var parsed types.Result
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &parsed), "Line should be valid JSON")

	assert.Equal(t, "https://api.openai.com", parsed.Target)
	assert.Equal(t, "OpenAI API", parsed.Service)
}

func TestJSONLWriter_WriteMultipleResults(t *testing.T) {
	buf := &bytes.Buffer{}
	writer := NewJSONLWriter(buf)

	results := []types.Result{
		{
			Target:         "https://api.openai.com",
			Service:        "OpenAI API",
			MatchedRequest: "openai-completion",
			Category:       "llm",
			Specificity:    75,
		},
		{
			Target:         "https://api.anthropic.com",
			Service:        "Anthropic API",
			MatchedRequest: "anthropic-messages",
			Category:       "llm",
			Specificity:    75,
		},
	}

	err := writer.Write(results)
	require.NoError(t, err, "Write should not fail")

	output := buf.String()
	lines := strings.Split(strings.TrimSpace(output), "\n")
	require.Len(t, lines, 2, "Should have 2 lines")

	var parsed1, parsed2 types.Result
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &parsed1), "Line 1 should be valid JSON")
	require.NoError(t, json.Unmarshal([]byte(lines[1]), &parsed2), "Line 2 should be valid JSON")

	assert.Equal(t, "OpenAI API", parsed1.Service)
	assert.Equal(t, "Anthropic API", parsed2.Service)
}

func TestNewWriter_JSONL(t *testing.T) {
	buf := &bytes.Buffer{}
	writer, err := NewWriter("jsonl", buf)
	require.NoError(t, err, "NewWriter should not fail")

	require.NotNil(t, writer, "NewWriter should not return nil")

	results := []types.Result{
		{
			Target:  "https://test.com",
			Service: "Test",
		},
	}

	err = writer.Write(results)
	require.NoError(t, err, "Write should not fail")

	output := buf.String()
	lines := strings.Split(strings.TrimSpace(output), "\n")
	require.Len(t, lines, 1, "Should have 1 line")
}

func TestTableWriter_AuthRequired(t *testing.T) {
	buf := &bytes.Buffer{}
	writer := NewTableWriter(buf)

	results := []types.Result{
		{
			Target:       "https://api.example.com/v1/models",
			Service:      "openai-compatible",
			Category:     "generic",
			Specificity:  1,
			AuthRequired: true,
		},
	}

	err := writer.Write(results)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "required")
}

func TestTableWriter_AuthOpen(t *testing.T) {
	buf := &bytes.Buffer{}
	writer := NewTableWriter(buf)

	results := []types.Result{
		{
			Target:       "https://api.example.com/v1/models",
			Service:      "ollama",
			Category:     "self-hosted",
			Specificity:  100,
			AuthRequired: false,
		},
	}

	err := writer.Write(results)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "open")
}

func TestTableWriterModelsAndError(t *testing.T) {
	tests := []struct {
		name           string
		result         types.Result
		expectInOutput []string
	}{
		{
			name: "with models",
			result: types.Result{
				Target:         "https://example.com",
				Service:        "ollama",
				MatchedRequest: "/api/tags",
				Category:       "self-hosted",
				Specificity:    100,
				Models:         []string{"llama3.2:1b", "mistral:7b"},
			},
			expectInOutput: []string{"MODELS", "llama3.2:1b", "mistral:7b"},
		},
		{
			name: "with error",
			result: types.Result{
				Target:         "https://example.com",
				Service:        "openai",
				MatchedRequest: "/v1/chat",
				Category:       "cloud-managed",
				Specificity:    75,
				Error:          "401 unauthorized",
			},
			expectInOutput: []string{"ERROR", "401 unauthorized"},
		},
		{
			name: "with models error",
			result: types.Result{
				Target:         "https://example.com",
				Service:        "azure-openai",
				MatchedRequest: "/openai/models",
				Category:       "cloud-managed",
				Specificity:    92,
				AuthRequired:   true,
				ModelsError:    "models request returned 401",
			},
			expectInOutput: []string{"ERROR", "models request returned 401", "required"},
		},
		{
			name: "empty models and error",
			result: types.Result{
				Target:         "https://example.com",
				Service:        "test",
				MatchedRequest: "/health",
				Category:       "test",
				Specificity:    50,
			},
			expectInOutput: []string{"MODELS", "ERROR"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			writer := NewTableWriter(&buf)

			err := writer.Write([]types.Result{tt.result})
			require.NoError(t, err)

			output := buf.String()
			for _, expected := range tt.expectInOutput {
				assert.Contains(t, output, expected, "expected %q in output", expected)
			}
		})
	}
}

func TestTableWriter_VersionColumn(t *testing.T) {
	buf := &bytes.Buffer{}
	err := NewTableWriter(buf).Write([]types.Result{{
		Target:   "https://mcp.example.com",
		Service:  "MCP Server",
		Metadata: map[string]string{"protocol_version": "2026-07-28"},
	}})
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "VERSION")
	assert.Contains(t, out, "2026-07-28")
}
