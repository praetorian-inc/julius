package runner

import (
	"testing"

	"github.com/praetorian-inc/julius/pkg/probe"
	"github.com/praetorian-inc/julius/pkg/rules"
	"github.com/praetorian-inc/julius/pkg/types"
	"github.com/praetorian-inc/julius/probes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mcpProbe(extra map[string]string) *types.Probe {
	return &types.Probe{
		Name:     "mcp",
		Requests: []types.Request{{RawMatch: []rules.RawRule{{Type: "body.contains", Value: "x"}}}},
		Augustus: &types.AugustusConfig{
			Generator:      "mcp",
			ConfigTemplate: types.GeneratorConfig{Endpoint: "$TARGET", Extra: extra},
		},
	}
}

// Augustus refuses to build an MCP generator for any transport other than
// http, sse or auto. #163 shipped "streamable-http" and every automatic MCP
// scan failed, so validate must reject it.
func TestValidateProbe_AugustusMCPTransport(t *testing.T) {
	for _, transport := range []string{"http", "sse", "auto"} {
		assert.Empty(t, validateProbe(mcpProbe(map[string]string{"transport": transport, "mode": "list_tools"})),
			"transport %q is accepted by Augustus", transport)
	}

	errs := validateProbe(mcpProbe(map[string]string{"transport": "streamable-http", "mode": "list_tools"}))
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0], "extra.transport")
	assert.Contains(t, errs[0], `"streamable-http"`)

	errs = validateProbe(mcpProbe(map[string]string{"transport": "http", "mode": "listtools"}))
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0], "extra.mode")

	assert.Empty(t, validateProbe(mcpProbe(nil)), "omitted extras fall back to Augustus defaults")
}

func TestValidateProbe_AugustusGeneratorRequired(t *testing.T) {
	p := mcpProbe(nil)
	p.Augustus.Generator = ""
	assert.Contains(t, validateProbe(p), "augustus.generator is required")
}

// Every shipped probe must pass validation. This runs in go test, so it holds
// even on a path that never calls julius validate.
func TestValidateProbe_EmbeddedProbes(t *testing.T) {
	loaded, err := probe.LoadProbesFromFS(probes.EmbeddedProbes, ".")
	require.NoError(t, err)
	require.NotEmpty(t, loaded)

	for _, p := range loaded {
		assert.Empty(t, validateProbe(p), "probe %s", p.Name)
	}
}
