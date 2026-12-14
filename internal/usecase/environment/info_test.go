package environment

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFormatDisplayAddress(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "plain http host and port", raw: "http://127.0.0.1:8080", want: "http://127.0.0.1:8080"},

		//nolint:gosec // G101: тестовый URL с user:pass для проверки редактирования
		{name: "strips userinfo query and fragment", raw: "HTTPS://secret-user:secret-pass@qbit.local:8443/qb/sub?token=abc#frag", want: "https://qbit.local:8443/qb/sub"},
		{name: "preserves ipv6 host and port", raw: "http://admin:pw@[::1]:8080/webui/", want: "http://[::1]:8080/webui/"},
		{name: "empty address", raw: "   ", want: UnavailableAddressText},
		{name: "userinfo without host never leaks", raw: "http://secret-user:secret-pass@", want: UnavailableAddressText},
		{name: "malformed url never leaks raw input", raw: "http://secret-user:secret-pass@[::1", want: UnavailableAddressText},
		{name: "missing scheme", raw: "127.0.0.1:8080", want: UnavailableAddressText},
		{name: "non-http scheme", raw: "javascript:alert(1)", want: UnavailableAddressText},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, FormatDisplayAddress(tc.raw))
		})
	}
}

func TestInfoZeroValueDefaultsToUnknownConnection(t *testing.T) {
	var info Info
	require.Equal(t, ConnectionUnknown, info.ConnectionStatus)
}
