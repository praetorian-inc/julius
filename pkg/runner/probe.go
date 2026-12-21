package runner

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/praetorian-inc/julius/pkg/output"
	"github.com/praetorian-inc/julius/pkg/probe"
	"github.com/praetorian-inc/julius/pkg/scanner"
	"github.com/praetorian-inc/julius/pkg/types"
	"github.com/spf13/cobra"
)

var (
	targetsFile   string
	augustusFlag  bool
	basePaths     string
	customHeaders []string
)

var probeCmd = &cobra.Command{
	Use:   "probe [targets...]",
	Short: "Probe targets to identify LLM services",
	Long: `Probe one or more targets to identify which LLM service they are using.

Targets can be specified in three ways:
  1. As command line arguments: julius probe https://api.example.com
  2. From a file: julius probe -f targets.txt
  3. From stdin: cat targets.txt | julius probe -

A target without a scheme is tried over HTTPS. If it names a port other than
443 and the server there speaks plain HTTP, http:// is used instead.

Examples:
  julius probe https://api.example.com
  julius probe -f targets.txt
  cat targets.txt | julius probe -
  julius probe https://api1.example.com https://api2.example.com`,
	RunE: runProbe,
}

func runProbe(cmd *cobra.Command, args []string) error {
	rawTargets, err := loadTargets(args, os.Stdin)
	if err != nil {
		return fmt.Errorf("loading targets: %w", err)
	}

	// Normalize all targets (trim whitespace, remove trailing slashes, add scheme if missing)
	targets := normalizeTargets(rawTargets)

	if len(targets) == 0 {
		return fmt.Errorf("no targets specified. Use --help for usage information")
	}

	loadedProbes, err := loadProbes()
	if err != nil {
		return fmt.Errorf("loading probes: %w", err)
	}

	if len(loadedProbes) == 0 {
		return fmt.Errorf("no probe definitions found")
	}

	loadedProbes = expandWithBasePaths(loadedProbes)

	tlsConfig, err := buildTLSConfig()
	if err != nil {
		return fmt.Errorf("building TLS config: %w", err)
	}

	proxy, err := buildProxyURL()
	if err != nil {
		return fmt.Errorf("building proxy config: %w", err)
	}

	headers, err := parseHeaders(customHeaders)
	if err != nil {
		return fmt.Errorf("parsing headers: %w", err)
	}

	timeoutDuration := time.Duration(timeout) * time.Second
	s := scanner.NewScanner(
		scanner.WithTimeout(timeoutDuration),
		scanner.WithConcurrency(concurrency),
		scanner.WithMaxResponseSize(maxResponseSize),
		scanner.WithTLSConfig(tlsConfig),
		scanner.WithProxy(proxy),
		scanner.WithHeaders(headers),
	)

	var allResults []types.Result

	for _, t := range targets {
		target := t.url
		if t.bare {
			// A bare host:port may be a plain-HTTP server; check once per target.
			target = s.ResolveScheme(target)
		}
		targetPort := scanner.ExtractPort(target)
		sortedProbes := probe.SortProbesByPortHint(loadedProbes, targetPort)

		results := s.Scan(target, sortedProbes, augustusFlag)
		if len(results) > 0 {
			allResults = append(allResults, results...)
		} else if !quiet {
			fmt.Fprintf(os.Stderr, "No match found for %s\n", target)
		}
	}

	writer, err := output.NewWriter(outputFormat, os.Stdout)
	if err != nil {
		return fmt.Errorf("creating output writer: %w", err)
	}

	if err := writer.Write(allResults); err != nil {
		return fmt.Errorf("writing output: %w", err)
	}

	return nil
}

// scanTarget is a normalized target, remembering whether the user gave a scheme.
type scanTarget struct {
	url  string
	bare bool // no http:// or https:// given; https:// was assumed
}

func normalizeTargets(raw []string) []scanTarget {
	var out []scanTarget
	for _, t := range raw {
		n := scanner.NormalizeTarget(t)
		if n == "" {
			continue
		}
		out = append(out, scanTarget{url: n, bare: !scanner.HasScheme(t)})
	}
	return out
}

// loadTargets collects targets from every source given: positional arguments,
// the -f file, and stdin. Stdin is read when "-" is an argument, or when there
// are no arguments and no -f file and stdin is not a terminal.
func loadTargets(args []string, stdin *os.File) ([]string, error) {
	var targets []string
	readStdin := false
	for _, arg := range args {
		if arg == "-" {
			readStdin = true
			continue
		}
		targets = append(targets, arg)
	}

	if targetsFile != "" {
		f, err := os.Open(targetsFile)
		if err != nil {
			return nil, fmt.Errorf("opening targets file: %w", err)
		}
		defer func() { _ = f.Close() }()

		fileTargets, err := readTargetsFromReader(f)
		if err != nil {
			return nil, err
		}
		targets = append(targets, fileTargets...)
	}

	if !readStdin && len(args) == 0 && targetsFile == "" {
		stat, err := stdin.Stat()
		if err != nil {
			return nil, err
		}
		readStdin = stat.Mode()&os.ModeCharDevice == 0
	}

	if readStdin {
		stdinTargets, err := readTargetsFromReader(stdin)
		if err != nil {
			return nil, err
		}
		targets = append(targets, stdinTargets...)
	}

	return targets, nil
}

// readTargetsFromReader reads one target per line, skipping blank lines and
// lines starting with "#".
func readTargetsFromReader(r io.Reader) ([]string, error) {
	var targets []string
	scanner := bufio.NewScanner(r)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" && !strings.HasPrefix(line, "#") {
			targets = append(targets, line)
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading targets: %w", err)
	}

	return targets, nil
}

// parseHeaders parses "Key: Value" strings from the --header flag into a map.
// Duplicate keys use last-writer-wins semantics (same as curl -H).
func parseHeaders(raw []string) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	headers := make(map[string]string, len(raw))
	for _, h := range raw {
		key, value, ok := strings.Cut(h, ":")
		if !ok {
			return nil, fmt.Errorf("invalid header format %q (expected \"Key: Value\")", h)
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, fmt.Errorf("invalid header format %q (empty header name)", h)
		}
		headers[key] = strings.TrimSpace(value)
	}
	return headers, nil
}

// expandWithBasePaths expands probes with base path prefixes from the --base-paths flag.
func expandWithBasePaths(probes []*types.Probe) []*types.Probe {
	if basePaths == "" {
		return probes
	}
	raw := strings.Split(basePaths, ",")
	parts := make([]string, 0, len(raw))
	for _, p := range raw {
		if t := strings.TrimSpace(p); t != "" {
			parts = append(parts, t)
		}
	}
	return probe.ExpandWithBasePaths(probes, parts)
}

func init() {
	rootCmd.AddCommand(probeCmd)
	probeCmd.Flags().StringVarP(&targetsFile, "file", "f", "", "Read targets from file")
	probeCmd.Flags().BoolVar(&augustusFlag, "augustus", false, "Include Augustus generator configs in output")
	probeCmd.Flags().StringVar(&basePaths, "base-paths", "", "Comma-separated path prefixes to prepend to probe paths (e.g., /api,/proxy)")
	probeCmd.Flags().StringArrayVarP(&customHeaders, "header", "H", nil, "Custom HTTP header (e.g., \"Authorization: Bearer token\"). Can be specified multiple times")
}
