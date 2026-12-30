package scanner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itchyny/gojq"
	"github.com/tmaxmax/go-sse"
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

func extractFromBody(body []byte, extracts map[string]string) map[string]string {
	queries := make(map[string]*gojq.Query, len(extracts))
	for field, expr := range extracts {
		if query, err := gojq.Parse(expr); err == nil {
			queries[field] = query
		}
	}
	if len(queries) == 0 {
		return nil
	}

	var data any
	if err := json.Unmarshal(body, &data); err == nil {
		return extractMetadata(data, queries)
	}

	for event, err := range sse.Read(bytes.NewReader(body), &sse.ReadConfig{MaxEventSize: len(body)}) {
		if err != nil {
			break
		}
		var data any
		if err := json.Unmarshal([]byte(event.Data), &data); err != nil {
			continue
		}
		if metadata := extractMetadata(data, queries); metadata != nil {
			return metadata
		}
	}
	return nil
}

func extractMetadata(data any, queries map[string]*gojq.Query) map[string]string {
	var result map[string]string
	for field, query := range queries {
		value, ok := query.Run(data).Next()
		if !ok {
			continue
		}
		s, ok := value.(string)
		if !ok {
			continue
		}
		s = sanitizeMetadataValue(s)
		if s == "" {
			continue
		}
		if result == nil {
			result = make(map[string]string, len(queries))
		}
		result[field] = s
	}
	return result
}

const maxMetadataBytes = 256

var ansiEscRe = regexp.MustCompile(`(?:\x1b\[|\x{009b})[0-?]*[ -/]*[@-~]`)

func sanitizeMetadataValue(s string) string {
	var sanitized strings.Builder
	for _, r := range ansiEscRe.ReplaceAllString(s, "") {
		if unicode.IsControl(r) {
			continue
		}
		if sanitized.Len()+utf8.RuneLen(r) > maxMetadataBytes {
			break
		}
		sanitized.WriteRune(r)
	}
	return sanitized.String()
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
