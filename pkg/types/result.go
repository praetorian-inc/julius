package types

type Result struct {
	Target           string            `json:"target"`
	Service          string            `json:"service"`
	MatchedRequest   string            `json:"matched_request"`
	Category         string            `json:"category"`
	Specificity      int               `json:"specificity"`
	AuthRequired     bool              `json:"auth_required"`
	Metadata         map[string]string `json:"metadata,omitempty"`
	Models           []string          `json:"models,omitempty"`
	GeneratorConfigs []GeneratorConfig `json:"generator_configs,omitempty"`
	// ModelsError records why the probe's model listing failed (for example
	// a 401 from an auth-gated endpoint). It does not undo the match: the
	// service was still identified, so the result is a valid detection.
	ModelsError string `json:"models_error,omitempty"`
	// Error is reserved for failures that make the result itself unusable.
	// A failed model listing is reported in ModelsError, never here.
	Error string `json:"error,omitempty"`
}

type OutputWriter interface {
	Write(results []Result) error
}
