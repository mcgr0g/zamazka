package domain_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestNormalizeRemuxTrackLanguage(t *testing.T) {
	t.Parallel()

	require.Equal(t, "rus", domain.NormalizeRemuxTrackLanguage("ru"))
	require.Equal(t, "rus", domain.NormalizeRemuxTrackLanguage(" RUS "))
	require.Equal(t, "rus", domain.NormalizeRemuxTrackLanguage("Russian"))
	require.Equal(t, "eng", domain.NormalizeRemuxTrackLanguage("en"))
	require.Equal(t, "eng", domain.NormalizeRemuxTrackLanguage("English"))
	require.Equal(t, "jpn", domain.NormalizeRemuxTrackLanguage("ja"))
	require.Equal(t, "jpn", domain.NormalizeRemuxTrackLanguage("jp"))
	require.Equal(t, "jpn", domain.NormalizeRemuxTrackLanguage("jap"))
	require.Equal(t, "jpn", domain.NormalizeRemuxTrackLanguage("Japanese"))
	require.Equal(t, "ger", domain.NormalizeRemuxTrackLanguage("ger"))
	require.Equal(t, "und", domain.NormalizeRemuxTrackLanguage(""))
	require.Equal(t, "und", domain.NormalizeRemuxTrackLanguage("unknown"))
	require.Equal(t, "und", domain.NormalizeRemuxTrackLanguage("123"))
}

func TestBuildEpisodeFingerprint(t *testing.T) {
	t.Parallel()

	baseTracks := []domain.AnimeEpisodeTrackPlan{
		{
			Kind:       domain.AnimeTrackKindAudio,
			Group:      "AniDUB",
			Language:   "ru",
			SourcePath: "Show/RUS Sound/AniDUB/01.mka",
		},
		{
			Kind:       domain.AnimeTrackKindSubtitles,
			Group:      "Cafesubs",
			Language:   "en",
			SourcePath: "Show/ENG Subs/Cafesubs/01.ass",
		},
	}
	baseFonts := []string{"Show/Fonts/b.ttf", "Show/Fonts/a.otf"}

	baseFP := domain.BuildEpisodeFingerprint("Show - S01E01.mkv", "Show/01.mkv", baseTracks, baseFonts)
	require.Len(t, baseFP, 64)

	t.Run("font order and path slashes and equivalent language aliases normalize identically", func(t *testing.T) {
		t.Parallel()

		equivTracks := []domain.AnimeEpisodeTrackPlan{
			{
				Kind:           domain.AnimeTrackKindAudio,
				Group:          "  AniDUB ",
				Language:       "rus",
				SourcePath:     `\Show\RUS Sound\AniDUB\01.mka`,
				FlatTargetName: "ignored-by-remux-fp.mka",
			},
			{
				Kind:       domain.AnimeTrackKindSubtitles,
				Group:      "Cafesubs",
				Language:   "English",
				SourcePath: "Show/ENG Subs/Cafesubs/01.ass",
			},
		}
		equivFP := domain.BuildEpisodeFingerprint(
			" Show - S01E01.mkv ",
			`\Show\01.mkv`,
			equivTracks,
			[]string{"Show/Fonts/a.otf", `\Show\Fonts\b.ttf`},
		)
		require.Equal(t, baseFP, equivFP)
	})

	t.Run("changes when track order, kind, language, group, video, target name or fonts change", func(t *testing.T) {
		t.Parallel()

		// Swapped track order
		reordered := domain.BuildEpisodeFingerprint("Show - S01E01.mkv", "Show/01.mkv", []domain.AnimeEpisodeTrackPlan{baseTracks[1], baseTracks[0]}, baseFonts)
		require.NotEqual(t, baseFP, reordered)

		// Changed track kind
		kindChanged := domain.BuildEpisodeFingerprint("Show - S01E01.mkv", "Show/01.mkv", []domain.AnimeEpisodeTrackPlan{
			{Kind: domain.AnimeTrackKindSubtitles, Group: "AniDUB", Language: "ru", SourcePath: "Show/RUS Sound/AniDUB/01.mka"},
			baseTracks[1],
		}, baseFonts)
		require.NotEqual(t, baseFP, kindChanged)

		// Changed track language
		langChanged := domain.BuildEpisodeFingerprint("Show - S01E01.mkv", "Show/01.mkv", []domain.AnimeEpisodeTrackPlan{
			{Kind: domain.AnimeTrackKindAudio, Group: "AniDUB", Language: "ja", SourcePath: "Show/RUS Sound/AniDUB/01.mka"},
			baseTracks[1],
		}, baseFonts)
		require.NotEqual(t, baseFP, langChanged)

		// Changed track group
		groupChanged := domain.BuildEpisodeFingerprint("Show - S01E01.mkv", "Show/01.mkv", []domain.AnimeEpisodeTrackPlan{
			{Kind: domain.AnimeTrackKindAudio, Group: "SHIZA", Language: "ru", SourcePath: "Show/RUS Sound/AniDUB/01.mka"},
			baseTracks[1],
		}, baseFonts)
		require.NotEqual(t, baseFP, groupChanged)

		// Changed target name
		targetChanged := domain.BuildEpisodeFingerprint("Show - S01E02.mkv", "Show/01.mkv", baseTracks, baseFonts)
		require.NotEqual(t, baseFP, targetChanged)

		// Changed video path
		videoChanged := domain.BuildEpisodeFingerprint("Show - S01E01.mkv", "Show/01_alt.mkv", baseTracks, baseFonts)
		require.NotEqual(t, baseFP, videoChanged)

		// Changed fonts
		fontsChanged := domain.BuildEpisodeFingerprint("Show - S01E01.mkv", "Show/01.mkv", baseTracks, []string{"Show/Fonts/a.otf"})
		require.NotEqual(t, baseFP, fontsChanged)
	})
}

func TestBuildAnimeRemuxTargetPaths(t *testing.T) {
	t.Parallel()

	require.Equal(t, "Fate stay night", domain.SanitizePathComponent("Fate/stay\\night"))
	require.Equal(t, "Title Test", domain.SanitizePathComponent("Title: *?\"<>| Test.. "))
	require.Equal(t, "Re Zero", domain.SanitizePathComponent("Re:Zero"))
	require.Equal(t, "", domain.SanitizePathComponent(".."))
	require.Equal(t, "", domain.SanitizePathComponent(":::"))

	require.Equal(t, "Season 02", domain.AnimeSeasonFolderName("S02"))
	require.Equal(t, "Season 00", domain.AnimeSeasonFolderName("0"))
	require.Equal(t, "Season OVA", domain.AnimeSeasonFolderName("OVA"))
	require.Equal(t, "Season 01", domain.AnimeSeasonFolderName(""))

	base := filepath.Join(string(filepath.Separator)+"media", "anime")
	dir, err := domain.BuildAnimeRemuxTargetDir(base, "Fate:Zero", "S01")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(base, "Fate Zero", "Season 01"), dir)

	_, err = domain.BuildAnimeRemuxTargetDir("   ", "Frieren", "S01")
	require.ErrorIs(t, err, domain.ErrAnimeProcTargetCategoryNotSet)

	_, err = domain.BuildAnimeRemuxTargetDir(base, ":::", "S01")
	require.Error(t, err)

	epPath, err := domain.BuildAnimeRemuxEpisodeTargetPath(base, "Frieren", "S01", &domain.AnimeEpisodePlan{
		EpisodeNumber:   1,
		RemuxTargetName: "Frieren - S01E01.mkv",
	})
	require.NoError(t, err)
	require.Equal(t, filepath.Join(base, "Frieren", "Season 01", "Frieren - S01E01.mkv"), epPath)

	epFallbackPath, err := domain.BuildAnimeRemuxEpisodeTargetPath(base, "Frieren", "S01", &domain.AnimeEpisodePlan{
		EpisodeNumber:  2,
		BaseTargetName: "Frieren - S01E02",
	})
	require.NoError(t, err)
	require.Equal(t, filepath.Join(base, "Frieren", "Season 01", "Frieren - S01E02.mkv"), epFallbackPath)
}
