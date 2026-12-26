package domain

import "testing"

func TestExternalLookupSourceValid(t *testing.T) {
	t.Parallel()

	cases := []struct {
		source ExternalLookupSource
		want   bool
	}{
		{ExternalLookupSourceTitleField, true},
		{ExternalLookupSourceFiles, true},
		{ExternalLookupSourceFolder, true},
		{"", false},
		{"manual", false},
	}

	for _, tc := range cases {
		if got := tc.source.Valid(); got != tc.want {
			t.Fatalf("source %q Valid() = %v, want %v", tc.source, got, tc.want)
		}
	}
}
