package web

import _ "embed"

// bulmaCSS holds the vendored Bulma 1.0.4 stylesheet embedded into the binary.
//
//go:embed static/bulma.min.css
var bulmaCSS []byte
