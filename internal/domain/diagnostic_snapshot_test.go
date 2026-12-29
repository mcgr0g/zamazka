package domain_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestDetectSnapshotCommonRootAndRelativePath(t *testing.T) {
	t.Parallel()

	require.Equal(t, "Show S01", domain.DetectSnapshotCommonRoot([]string{
		"Show S01/01.mkv",
		`Show S01\RUS Sound\01.mka`,
		"Show S01/poster.jpg",
	}))
	require.Equal(t, "", domain.DetectSnapshotCommonRoot([]string{
		"Show S01/01.mkv",
		"Other/02.mkv",
	}))
	require.Equal(t, "", domain.DetectSnapshotCommonRoot([]string{
		"01.mkv",
		"Show S01/02.mkv",
	}))
	require.Equal(t, "", domain.DetectSnapshotCommonRoot(nil))

	require.Equal(t, "RUS Sound/01.mka", domain.RelativeSnapshotPath(`Show S01\RUS Sound\01.mka`, "Show S01"))
	require.Equal(t, "Other/02.mkv", domain.RelativeSnapshotPath("Other/02.mkv", "Show S01"))
	require.Equal(t, "01.mkv", domain.RelativeSnapshotPath("01.mkv", ""))
	require.Equal(t, "", domain.RelativeSnapshotPath("   ", "Show S01"))
}

func TestBuildSnapshotDirectorySamples(t *testing.T) {
	t.Parallel()

	require.Nil(t, domain.BuildSnapshotDirectorySamples(nil, ""))

	samples := domain.BuildSnapshotDirectorySamples([]domain.SnapshotSampleInput{
		{Path: "Root/poster.jpg", Role: string(domain.AnimeFileRolePoster)},
		{Path: "Root/NC/ed1.mkv", Role: string(domain.AnimeFileRoleExtra)},
		{Path: "Root/RUS Sound/Team/ep03.mka", Role: string(domain.AnimeFileRoleAudio)},
		{Path: "Root/RUS Sound/Team/ep01.mka", Role: string(domain.AnimeFileRoleAudio)},
		{Path: "Root/RUS Sound/Team/ep02.mka", Role: string(domain.AnimeFileRoleAudio)},
		{Path: "Root/ep04.mkv", Role: string(domain.AnimeFileRoleMain)},
		{Path: "Root/ep01.mkv", Role: string(domain.AnimeFileRoleMain)},
		{Path: "Root/ep03.mkv", Role: string(domain.AnimeFileRoleMain)},
		{Path: "Root/ep02.mkv", Role: string(domain.AnimeFileRoleMain)},
		{Path: "Root/SP/sp01.MKV", Role: string(domain.AnimeFileRoleUnrecognized)},
	}, "Root")

	require.Len(t, samples, 5)
	// Role priority: unrecognized < main < audio < extra < poster.
	require.Equal(t, domain.SnapshotDirectorySample{
		Dir:     "SP",
		Role:    "unrecognized",
		Ext:     ".mkv",
		Count:   1,
		Samples: []string{"sp01.MKV"},
	}, samples[0])
	require.Equal(t, domain.SnapshotDirectorySample{
		Dir:       ".",
		Role:      "main",
		Ext:       ".mkv",
		Count:     4,
		Samples:   []string{"ep01.mkv", "ep02.mkv", "ep04.mkv"},
		Truncated: true,
	}, samples[1])
	require.Equal(t, domain.SnapshotDirectorySample{
		Dir:       "RUS Sound/Team",
		Role:      "audio",
		Ext:       ".mka",
		Count:     3,
		Samples:   []string{"ep01.mka", "ep02.mka", "ep03.mka"},
		Truncated: false,
	}, samples[2])
	require.Equal(t, "extra", samples[3].Role)
	require.Equal(t, "poster", samples[4].Role)
}

func TestBuildSnapshotFontsSummary(t *testing.T) {
	t.Parallel()

	require.Nil(t, domain.BuildSnapshotFontsSummary(nil, "Root"))

	summary := domain.BuildSnapshotFontsSummary([]string{
		"Root/fonts/a.ttf",
		"Root/SP/fonts/b.otf",
		"Root/fonts/c.ttf",
		"Root/rootfont.ttf",
	}, "Root")
	require.Equal(t, &domain.SnapshotFontsSummary{
		Count:       4,
		Directories: []string{".", "SP/fonts", "fonts"},
	}, summary)
}
