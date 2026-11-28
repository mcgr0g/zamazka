package types

import "fmt"

// AuthError describes a server rejection or a response without a valid session.
type AuthError struct {
	Message string
}

func (e *AuthError) Error() string {
	return fmt.Sprintf("qBittorrent authentication failed: %s", e.Message)
}

// AdapterError describes a failure to select or create the API adapter.
// Message is a static diagnostic, never configuration or an underlying error.
type AdapterError struct {
	Message string
}

func (e *AdapterError) Error() string {
	return "qBittorrent client creation failed: " + e.Message
}

// ConnectionKind identifies a safe transport failure category.
type ConnectionKind string

const (
	ConnectionNetwork ConnectionKind = "network"
	ConnectionTLS     ConnectionKind = "tls"
	ConnectionTimeout ConnectionKind = "timeout"
)

// ConnectionError exposes only a safe category in its text. The original
// transport error, which may contain credentials or URLs, is available via Unwrap.
type ConnectionError struct {
	Kind  ConnectionKind
	Cause error
}

func (e *ConnectionError) Error() string {
	switch e.Kind {
	case ConnectionTLS:
		return "qBittorrent TLS connection failed"
	case ConnectionTimeout:
		return "qBittorrent connection timed out"
	default:
		return "qBittorrent network connection failed"
	}
}

func (e *ConnectionError) Unwrap() error {
	return e.Cause
}
