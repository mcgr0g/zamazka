package web

import (
	"bytes"
	"testing"
)

func TestEmbeddedBulmaCSS(t *testing.T) {
	if len(bulmaCSS) == 0 {
		t.Fatal("embedded bulma.min.css must not be empty")
	}
	if !bytes.Contains(bulmaCSS, []byte("bulma.io v1.0.4")) {
		t.Fatal("embedded stylesheet must be Bulma 1.0.4")
	}
}
