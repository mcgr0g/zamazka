package environment

import "testing"

func TestFormatDisplayAddress(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "plain http host and port",
			raw:  "http://127.0.0.1:8080",
			want: "http://127.0.0.1:8080",
		},

		{
			name: "strips userinfo query and fragment preserving path",
			raw:  "HTTPS://secret-user:secret-pass@qbit.local:8443/qb/sub?token=abc#frag",
			want: "https://qbit.local:8443/qb/sub",
		},
		{
			name: "preserves ipv6 host and port",
			raw:  "http://admin:pw@[::1]:8080/webui/",
			want: "http://[::1]:8080/webui/",
		},
		{
			name: "empty address",
			raw:  "   ",
			want: UnavailableAddressText,
		},
		{
			name: "userinfo without host never leaks",
			raw:  "http://secret-user:secret-pass@",
			want: UnavailableAddressText,
		},
		{
			name: "malformed url never leaks raw input",
			raw:  "http://secret-user:secret-pass@[::1",
			want: UnavailableAddressText,
		},
		{
			name: "missing scheme",
			raw:  "127.0.0.1:8080",
			want: UnavailableAddressText,
		},
		{
			name: "non-http scheme",
			raw:  "javascript:alert(1)",
			want: UnavailableAddressText,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatDisplayAddress(tc.raw); got != tc.want {
				t.Fatalf("FormatDisplayAddress(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestInfoZeroValueDefaultsToUnknownConnection(t *testing.T) {
	var info Info
	if info.ConnectionStatus != ConnectionUnknown {
		t.Fatalf("expected zero-value Info.ConnectionStatus to be ConnectionUnknown, got %v", info.ConnectionStatus)
	}
}
