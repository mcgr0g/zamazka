package domain_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestMatchingRemuxTags(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		tags   []string
		target string
		want   []string
	}{
		{
			name:   "empty target",
			tags:   []string{"zamazano"},
			target: "   ",
			want:   nil,
		},
		{
			name:   "empty tags",
			tags:   nil,
			target: "zamazano",
			want:   nil,
		},
		{
			name:   "no match",
			tags:   []string{"subs", "anime"},
			target: "zamazano",
			want:   nil,
		},
		{
			name:   "case insensitive match preserves actual casing",
			tags:   []string{"subs", " Zamazano "},
			target: " zamazano ",
			want:   []string{"Zamazano"},
		},
		{
			name:   "multiple casing duplicates returned in order and deduplicated",
			tags:   []string{"Zamazano", "subs", "zamazano", "Zamazano", "ZAMAZANO"},
			target: "zamazano",
			want:   []string{"Zamazano", "zamazano", "ZAMAZANO"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := domain.MatchingRemuxTags(tc.tags, tc.target)
			require.Equal(t, tc.want, got)
			require.Equal(t, len(tc.want) > 0, domain.HasRemuxTag(tc.tags, tc.target))
		})
	}
}
