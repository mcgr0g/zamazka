package environment

import (
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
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
		{name: "external lookup loopback ipv4 endpoint", raw: "http://127.0.0.1:8888/search", want: "http://127.0.0.1:8888/search"},
		{name: "external lookup localhost endpoint", raw: "http://localhost:8888", want: "http://localhost:8888"},
		{name: "external lookup lan endpoint", raw: "http://192.168.1.20:8080/searxng", want: "http://192.168.1.20:8080/searxng"},
		//nolint:gosec // G101: тестовый URL внешнего поиска с user:pass для проверки редактирования
		{name: "external lookup strips userinfo query and fragment", raw: "https://api-user:api-key@searx.local:8443/search?q=matrix&format=json#results", want: "https://searx.local:8443/search"},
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
	require.Equal(t, domain.ExternalLookupStatusKind(""), info.ExternalLookupStatus)
	require.Equal(t, domain.ExternalLookupMisconfigNone, info.ExternalLookupMisconfigReason)
	require.Empty(t, info.ExternalLookupLanguage)
}

func TestInfoExternalLookupFields(t *testing.T) {
	tests := []struct {
		name            string
		enabled         bool
		status          domain.ExternalLookupStatusKind
		misconfigReason domain.ExternalLookupMisconfigReason
		provider        string
		endpoint        string
		language        string
	}{
		{
			name:   "disabled",
			status: domain.ExternalLookupDisabled,
		},
		{
			name:            "misconfigured",
			enabled:         true,
			status:          domain.ExternalLookupMisconfigured,
			misconfigReason: domain.ExternalLookupMisconfigInvalidEndpoint,
			provider:        "searxng",
			endpoint:        UnavailableAddressText,
			language:        "ru",
		},
		{
			name:            "ready",
			enabled:         true,
			status:          domain.ExternalLookupReady,
			misconfigReason: domain.ExternalLookupMisconfigNone,
			provider:        "searxng",
			endpoint:        "http://192.168.1.20:8888",
			language:        "ru-RU",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info := Info{
				ExternalLookupEnabled:         tc.enabled,
				ExternalLookupStatus:          tc.status,
				ExternalLookupMisconfigReason: tc.misconfigReason,
				ExternalLookupProvider:        tc.provider,
				ExternalLookupEndpoint:        tc.endpoint,
				ExternalLookupLanguage:        tc.language,
			}

			require.Equal(t, tc.enabled, info.ExternalLookupEnabled)
			require.Equal(t, tc.status, info.ExternalLookupStatus)
			require.Equal(t, tc.misconfigReason, info.ExternalLookupMisconfigReason)
			require.Equal(t, tc.provider, info.ExternalLookupProvider)
			require.Equal(t, tc.endpoint, info.ExternalLookupEndpoint)
			require.Equal(t, tc.language, info.ExternalLookupLanguage)
		})
	}
}
