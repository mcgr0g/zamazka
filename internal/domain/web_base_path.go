package domain

import (
	"errors"
	"fmt"
	"strings"
)

// NormalizeWebBasePath validates and normalizes a Web UI base path prefix.
// Empty string and "/" normalize to "". Non-empty prefixes must start with "/",
// contain only safe ASCII path characters without ServeMux wildcards or
// delimiters, and contain no empty, "." or ".." segments.
func NormalizeWebBasePath(raw string) (string, error) {
	if raw == "" || raw == "/" {
		return "", nil
	}
	if !strings.HasPrefix(raw, "/") {
		return "", errors.New("non-empty base path must start with '/'")
	}
	for i := range len(raw) {
		ch := raw[i]
		if ch <= ' ' || ch >= 0x7f {
			return "", errors.New("base path must not contain whitespace, control, or non-ASCII characters")
		}
		if !isSafeBasePathChar(ch) {
			return "", fmt.Errorf("base path contains disallowed character %q", ch)
		}
	}

	trimmed := strings.TrimSuffix(raw, "/")
	if trimmed == "" {
		return "", errors.New("base path contains empty segment")
	}
	for seg := range strings.SplitSeq(trimmed[1:], "/") {
		if seg == "" || seg == "." || seg == parentDirSegment {
			return "", fmt.Errorf("base path contains invalid segment %q", seg)
		}
	}
	return trimmed, nil
}

// isSafeBasePathChar allows RFC 3986 unreserved characters plus '/', ':', and '@'
// while rejecting ServeMux wildcard markers ('{', '}'), HTML/URL delimiters,
// quotes, '*', non-ASCII bytes, whitespace, and control characters.
func isSafeBasePathChar(ch byte) bool {
	if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
		return true
	}
	switch ch {
	case '/', '-', '.', '_', '~', ':', '@':
		return true
	default:
		return false
	}
}
