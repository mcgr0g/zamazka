package web

import (
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEmbeddedBulmaCSS(t *testing.T) {
	require.NotEmpty(t, bulmaCSS)
	require.Contains(t, string(bulmaCSS), "bulma.io v1.0.4")
	require.Equal(t, fmt.Sprintf(`"%x"`, sha256.Sum256(bulmaCSS)), bulmaETag)
}

func TestIfNoneMatchMatches(t *testing.T) {
	const etag = `"abc123"`
	for _, tc := range []struct {
		name    string
		headers []string
		want    bool
	}{
		{name: "exact quoted match", headers: []string{`"abc123"`}, want: true},
		{name: "weak match", headers: []string{`W/"abc123"`}, want: true},
		{name: "list with weak match", headers: []string{`"other", W/"abc123", "third"`}, want: true},
		{name: "multiple header values", headers: []string{`"first"`, `"abc123"`}, want: true},
		{name: "wildcard", headers: []string{"*"}, want: true},
		{name: "mismatch", headers: []string{`"other"`}, want: false},
		{name: "empty header", headers: []string{"", "   "}, want: false},
		{name: "no headers", headers: nil, want: false},
		{name: "unquoted ignored", headers: []string{"abc123"}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, ifNoneMatchMatches(tc.headers, etag))
		})
	}
}
