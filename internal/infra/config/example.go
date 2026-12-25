package config

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const examplePlaceholder = "CHANGE_ME"

// WriteExample writes the embedded TOML preserving its comments, structure,
// and section ordering while replacing credentials with placeholders and
// clearing external_lookup.api_key.
// It does not consult the filesystem or the process environment.
func WriteExample(w io.Writer) error {
	out, err := renderExample(defaultConfigFile)
	if err != nil {
		return fmt.Errorf("write configuration example: %w", err)
	}
	if _, err := w.Write(out); err != nil {
		return fmt.Errorf("write configuration example: %w", err)
	}
	return nil
}

func renderExample(raw []byte) ([]byte, error) {
	lines := strings.Split(string(raw), "\n")
	section := ""
	replaced := make(map[string]bool, 3)

	for i, line := range lines {
		content, cr := strings.CutSuffix(line, "\r")
		if nextSection, ok := parseTOMLSectionHeader(content); ok {
			section = nextSection
			continue
		}
		if updated, field, ok := redactExampleLine(section, content); ok {
			replaced[field] = true
			if cr {
				updated += "\r"
			}
			lines[i] = updated
		}
	}

	if !replaced["qbittorrent.username"] || !replaced["qbittorrent.password"] || !replaced["external_lookup.api_key"] {
		return nil, errors.New("embedded config.toml is missing expected credential fields")
	}

	out := []byte(strings.Join(lines, "\n"))
	if err := verifyRenderedExample(out); err != nil {
		return nil, err
	}
	return out, nil
}

func redactExampleLine(section, content string) (updated, field string, matched bool) {
	switch section {
	case "qbittorrent":
		if updated, matched = replaceTOMLStringLine(content, "username", examplePlaceholder); matched {
			return updated, "qbittorrent.username", true
		}
		if updated, matched = replaceTOMLStringLine(content, "password", examplePlaceholder); matched {
			return updated, "qbittorrent.password", true
		}
	case "external_lookup":
		if updated, matched = replaceTOMLStringLine(content, "api_key", ""); matched {
			return updated, "external_lookup.api_key", true
		}
	}
	return content, "", false
}

func verifyRenderedExample(out []byte) error {
	v, err := decodeTOML(out, EmbeddedSource)
	if err != nil {
		return err
	}
	if v.GetString("qbittorrent.username") != examplePlaceholder ||
		v.GetString("qbittorrent.password") != examplePlaceholder ||
		v.GetString("external_lookup.api_key") != "" {
		return errors.New("rendered example did not redact expected credential fields")
	}
	return nil
}

func parseTOMLSectionHeader(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "[") {
		return "", false
	}
	if strings.HasPrefix(trimmed, "[[") {
		// Array of tables: stop matching scalar table sections.
		return "", true
	}
	end := strings.IndexByte(trimmed, ']')
	if end < 0 {
		return "", false
	}
	after := strings.TrimSpace(trimmed[end+1:])
	if after != "" && !strings.HasPrefix(after, "#") {
		return "", false
	}
	return strings.TrimSpace(trimmed[1:end]), true
}

func replaceTOMLStringLine(line, key, replacement string) (string, bool) {
	trimmed := strings.TrimLeft(line, " \t")
	indent := line[:len(line)-len(trimmed)]
	if !strings.HasPrefix(trimmed, key) {
		return line, false
	}
	rest := trimmed[len(key):]
	trimmedRest := strings.TrimLeft(rest, " \t")
	if !strings.HasPrefix(trimmedRest, "=") {
		return line, false
	}
	eqPart := rest[:len(rest)-len(trimmedRest)+1]
	afterEq := trimmedRest[1:]
	valRest := strings.TrimLeft(afterEq, " \t")
	valLead := afterEq[:len(afterEq)-len(valRest)]
	comment := trailingTOMLComment(valRest)
	return indent + key + eqPart + valLead + strconv.Quote(replacement) + comment, true
}

func trailingTOMLComment(valRest string) string {
	switch {
	case strings.HasPrefix(valRest, `"`):
		escaped := false
		for i := 1; i < len(valRest); i++ {
			if escaped {
				escaped = false
				continue
			}
			if valRest[i] == '\\' {
				escaped = true
				continue
			}
			if valRest[i] == '"' {
				return valRest[i+1:]
			}
		}
	case strings.HasPrefix(valRest, `'`):
		if end := strings.IndexByte(valRest[1:], '\''); end >= 0 {
			return valRest[end+2:]
		}
	default:
		if idx := strings.IndexByte(valRest, '#'); idx >= 0 {
			return " " + valRest[idx:]
		}
	}
	return ""
}
