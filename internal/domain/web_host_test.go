package domain

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeWebHost(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			raw  string
			want string
		}{
			{"empty_defaults_to_loopback", "", DefaultWebHost},
			{"loopback_ipv4", "127.0.0.1", "127.0.0.1"},
			{"all_ipv4", "0.0.0.0", "0.0.0.0"},
			{"all_ipv6", "::", "::"},
			{"loopback_ipv6", "::1", "::1"},
			{"wildcard", "*", "*"},
			{"localhost", "localhost", "localhost"},
			{"mdns_hostname", "stone.local", "stone.local"},
			{"ipv6_with_zone", "fe80::1%eth0", "fe80::1%eth0"},
			{"max_label_len", strings.Repeat("a", 63), strings.Repeat("a", 63)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got, err := NormalizeWebHost(tc.raw)
				require.NoError(t, err)
				require.Equal(t, tc.want, got)
			})
		}
	})

	t.Run("invalid", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			raw  string
		}{
			{"only_spaces", "   "},
			{"surrounding_spaces", " 0.0.0.0 "},
			{"bracketed_ipv6", "[::1]"},
			{"host_with_port", "127.0.0.1:20260"},
			{"url_scheme", "http://0.0.0.0"},
			{"internal_space", "bad host"},
			{"leading_hyphen", "-bad"},
			{"trailing_hyphen", "bad-"},
			{"empty_label", "a..b"},
			{"trailing_dot", "stone.local."},
			{"non_ascii", "сервер.local"},
			{"control_char", "host\n"},
			{"too_long_label", strings.Repeat("a", 64)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := NormalizeWebHost(tc.raw)
				require.Error(t, err)
			})
		}
	})
}

func TestWebListenAddr(t *testing.T) {
	for _, tc := range []struct {
		name string
		host string
		port int
		want string
	}{
		{"empty_defaults_to_loopback", "", 20260, "127.0.0.1:20260"},
		{"loopback_ipv4", "127.0.0.1", 20260, "127.0.0.1:20260"},
		{"all_ipv4", "0.0.0.0", 20260, "0.0.0.0:20260"},
		{"wildcard", "*", 20260, ":20260"},
		{"ipv6_loopback", "::1", 8080, "[::1]:8080"},
		{"ipv6_all", "::", 20260, "[::]:20260"},
		{"hostname", "localhost", 20260, "localhost:20260"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, WebListenAddr(tc.host, tc.port))
		})
	}
}
