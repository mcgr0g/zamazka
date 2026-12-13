package config

import (
	"fmt"
	"io"
)

// WriteExample writes the embedded TOML with the password replaced by a placeholder.
// It does not consult the filesystem or the process environment.
func WriteExample(w io.Writer) error {
	v, err := decodeTOML(defaultConfigFile, EmbeddedSource)
	if err != nil {
		return err
	}
	v.Set("qbittorrent.password", "CHANGE_ME")
	v.Set("external_lookup.api_key", "")
	if err := v.WriteConfigTo(w); err != nil {
		return fmt.Errorf("write configuration example: %w", err)
	}
	return nil
}
