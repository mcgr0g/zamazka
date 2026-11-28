package types

import "fmt"

// AuthError возникает при ошибках аутентификации (403 Forbidden)
type AuthError struct {
	Message string
}

func (e *AuthError) Error() string {
	return fmt.Sprintf("qBittorrent authentication failed: %s", e.Message)
}

// ConnectionError возникает при сетевых ошибках или недоступности API
type ConnectionError struct {
	Message string
}

func (e *ConnectionError) Error() string {
	return fmt.Sprintf("qBittorrent connection failed: %s", e.Message)
}
