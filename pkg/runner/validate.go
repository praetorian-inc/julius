package runner

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/praetorian-inc/julius/pkg/probe"
	"github.com/praetorian-inc/julius/pkg/types"
	"github.com/spf13/cobra"
)

var validateCmd = &cobra.Command{
	Use:   "validate [directory]",
	Short: "Validate probe definition files",
	Long: `Validate probe definition YAML files in a directory.
Checks each file for proper YAML syntax and required fields.

Example:
  julius validate ./probes`,
	Args: cobra.ExactArgs(1),
	RunE: runValidate,
}

func runValidate(cmd *cobra.Command, args []string) error {
	dir := args[0]

	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("reading directory %s: %w", dir, err)
	}

	hasErrors := false
	validCount := 0
	errorCount := 0

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		filename := entry.Name()
		if !strings.HasSuffix(filename, ".yaml") && !strings.HasSuffix(filename, ".yml") {
			continue
		}

		path := filepath.Join(dir, filename)
		data, err := os.ReadFile(path)
		if err != nil {
			fmt.Printf("ERROR: %s - failed to read: %v\n", filename, err)
			hasErrors = true
			errorCount++
			continue
		}

		p, err := probe.ParseProbe(data)
		if err != nil {
			fmt.Printf("ERROR: %s - invalid YAML: %v\n", filename, err)
			hasErrors = true
			errorCount++
			continue
		}

		errs := validateProbe(p)
		if len(errs) > 0 {
			for _, e := range errs {
				fmt.Printf("ERROR: %s - %s\n", filename, e)
			}
			hasErrors = true
			errorCount++
			continue
		}

		fmt.Printf("OK: %s\n", filename)
		validCount++
	}

	fmt.Printf("\nValidation complete: %d valid, %d errors\n", validCount, errorCount)

	if hasErrors {
		return fmt.Errorf("validation failed with %d errors", errorCount)
	}

	return nil
}

func validateProbe(p *types.Probe) []string {
	var errors []string

	if p.Name == "" {
		errors = append(errors, "name is required")
	}

	if len(p.Requests) == 0 {
		errors = append(errors, "probe must have at least one request")
	}

	if p.Specificity < 0 || p.Specificity > 100 {
		errors = append(errors, fmt.Sprintf("specificity must be 0-100, got %d", p.Specificity))
	}

	if p.Require != "" && p.Require != types.RequireAny && p.Require != types.RequireAll {
		errors = append(errors, fmt.Sprintf("require must be '%s' or '%s', got '%s'", types.RequireAny, types.RequireAll, p.Require))
	}

	for i, req := range p.Requests {
		// An empty path is intentionally allowed: the request is then sent to the target
		// URL exactly as supplied (target + "" = target). This lets a probe classify the
		// URL it is handed rather than a fixed sub-path of it — required for services like
		// MCP whose endpoint path is not fixed and is discovered upstream (crawler/registry).
		if len(req.RawMatch) == 0 {
			errors = append(errors, fmt.Sprintf("request %d: at least one match rule is required", i))
		}
	}

	errors = append(errors, validateAugustus(p.Augustus)...)

	return errors
}

// augustusEnums lists generator config extras that Augustus checks against a
// fixed set of values. Augustus refuses to build the generator for any other
// value, so a wrong one breaks every automatic scan of that service: #163
// shipped transport "streamable-http" and every MCP scan failed. Keep these in
// step with Augustus internal/generators/mcp/config.go (Transports, Modes).
var augustusEnums = map[string]map[string][]string{
	"mcp": {
		"transport": {"http", "sse", "auto"},
		"mode":      {"tool_call", "list_tools"},
	},
}

func validateAugustus(a *types.AugustusConfig) []string {
	if a == nil {
		return nil
	}

	var errors []string
	if a.Generator == "" {
		errors = append(errors, "augustus.generator is required")
	}

	for _, key := range slices.Sorted(maps.Keys(augustusEnums[a.Generator])) {
		allowed := augustusEnums[a.Generator][key]
		value, ok := a.ConfigTemplate.Extra[key]
		if ok && !slices.Contains(allowed, value) {
			errors = append(errors, fmt.Sprintf("augustus.config_template.extra.%s must be one of %s for generator %q, got %q",
				key, strings.Join(allowed, ", "), a.Generator, value))
		}
	}

	return errors
}

func init() {
	rootCmd.AddCommand(validateCmd)
}
