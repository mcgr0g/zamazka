package web

import (
	"crypto/sha256"
	_ "embed"
	"fmt"
)

// bulmaCSS holds the vendored Bulma 1.0.4 stylesheet embedded into the binary.
//
//go:embed static/bulma.min.css
var bulmaCSS []byte

var bulmaETag = fmt.Sprintf(`"%x"`, sha256.Sum256(bulmaCSS))
