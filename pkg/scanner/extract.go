package scanner

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/itchyny/gojq"
)

// HasScheme reports whether target already names http:// or https://.
// NormalizeTarget adds https:// to targets without one; callers that want to
// detect plain-HTTP servers for such targets use Scanner.ResolveScheme.
func HasScheme(target string) bool {
	target = strings.TrimSpace(target)
	return strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://")
}

func NormalizeTarget(target string) string {
	target = strings.TrimSpace(target)

	if target == "" {
		return ""
	}

	if !HasScheme(target) {
		target = "https://" + target
	}

	u, err := url.Parse(target)
	if err != nil {
		return strings.TrimRight(target, "/")
	}

	// Strip trailing slashes from bare hosts (path is only slashes or empty).
	// Preserve trailing slashes on real paths so empty-path probes
	// test the exact URL supplied (e.g. https://host/mcp/).
	if strings.Trim(u.Path, "/") == "" {
		u.Path = ""
		return u.String()
	}

	return target
}

func NormalizeTargets(targets []string) []string {
	var normalized []string
	for _, t := range targets {
		n := NormalizeTarget(t)
		if n != "" {
			normalized = append(normalized, n)
		}
	}
	return normalized
}

func ExtractPort(target string) int {
	u, err := url.Parse(target)
	if err != nil {
		return 0
	}
	return portForURL(u)
}

func portForURL(u *url.URL) int {
	port := u.Port()
	if port != "" {
		p, err := strconv.Atoi(port)
		if err != nil {
			return 0
		}
		return p
	}

	switch u.Scheme {
	case "https":
		return 443
	case "http":
		return 80
	default:
		return 0
	}
}

func extractModels(body []byte, jqExpr string) ([]string, error) {
	var data any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}

	query, err := gojq.Parse(jqExpr)
	if err != nil {
		return nil, fmt.Errorf("invalid jq expression: %w", err)
	}

	var models []string
	iter := query.Run(data)
	for {
		v, ok := iter.Next()
		if !ok {
			break
		}
		if err, isErr := v.(error); isErr {
			return nil, fmt.Errorf("jq execution error: %w", err)
		}
		if s, ok := v.(string); ok {
			models = append(models, s)
		}
	}

	if models == nil {
		models = []string{}
	}

	return models, nil
}
