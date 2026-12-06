package web

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEmbeddedBulmaCSS(t *testing.T) {
	require.NotEmpty(t, bulmaCSS)
	require.Contains(t, string(bulmaCSS), "bulma.io v1.0.4")
}
