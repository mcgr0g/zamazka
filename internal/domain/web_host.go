package domain

import (
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

const (
	// DefaultWebHost — безопасный loopback-адрес прослушивания Web UI по умолчанию.
	DefaultWebHost = "127.0.0.1"
	// WildcardWebHost — алиас прослушивания на всех сетевых интерфейсах.
	WildcardWebHost = "*"

	maxHostnameLength = 253
	maxDNSLabelLength = 63
)

// NormalizeWebHost validates and normalizes the configured Web UI listen host.
// Empty string normalizes to DefaultWebHost ("127.0.0.1").
// Accepts "*", any valid IP address (IPv4/IPv6, including zone-qualified), or
// an ASCII DNS hostname without leading/trailing whitespace.
func NormalizeWebHost(raw string) (string, error) {
	if raw == "" {
		return DefaultWebHost, nil
	}
	if strings.TrimSpace(raw) != raw {
		return "", errors.New("web host must not contain leading or trailing whitespace")
	}
	if raw == WildcardWebHost {
		return WildcardWebHost, nil
	}
	if _, err := netip.ParseAddr(raw); err == nil {
		return raw, nil
	}
	if !isValidDNSHostname(raw) {
		return "", errors.New("web host must be a valid IP address, hostname, '*', or empty")
	}
	return raw, nil
}

// WebListenAddr converts a normalized host and port into a net.Listen TCP address.
// Empty host falls back to DefaultWebHost; WildcardWebHost ("*") listens on ":<port>".
func WebListenAddr(host string, port int) string {
	switch host {
	case "":
		return net.JoinHostPort(DefaultWebHost, strconv.Itoa(port))
	case WildcardWebHost:
		return net.JoinHostPort("", strconv.Itoa(port))
	default:
		return net.JoinHostPort(host, strconv.Itoa(port))
	}
}

func isValidDNSHostname(host string) bool {
	if host == "" || len(host) > maxHostnameLength {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if !isValidDNSLabel(label) {
			return false
		}
	}
	return true
}

func isValidDNSLabel(label string) bool {
	if label == "" || len(label) > maxDNSLabelLength {
		return false
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for i := range len(label) {
		ch := label[i]
		isAlpha := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
		isDigit := ch >= '0' && ch <= '9'
		if !isAlpha && !isDigit && ch != '-' {
			return false
		}
	}
	return true
}
