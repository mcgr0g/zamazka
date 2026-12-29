package mediaparse

import (
	"bytes"
	_ "embed"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

//go:embed testdata/anime_fixtures.toml
var animeFixturesTOML []byte

type animeFixtureFile struct {
	Fixtures []animeFixtureCase `mapstructure:"fixtures"`
}

type animeFixtureCase struct {
	Name        string   `mapstructure:"name"`
	Category    string   `mapstructure:"category"`
	TorrentName string   `mapstructure:"torrent_name"`
	RootFolder  string   `mapstructure:"root_folder"`
	Files       []string `mapstructure:"files"`
	Expected    struct {
		Title   string `mapstructure:"title"`
		Season  string `mapstructure:"season"`
		Episode string `mapstructure:"episode"`
	} `mapstructure:"expected"`
}

func testAnimeParser() *AnimeParser {
	return NewAnimeParser(
		[]ParseStrategy{
			{
				Name:          "Многопапочный релиз с внешними дорожками",
				FolderPattern: "%t TV-%s",
				FilePattern:   "%* S%s ep.%e%*",
			},
			{
				Name:          "Сизон пак с альтернативным разделителем",
				FolderPattern: "%t TV-%s",
				FilePattern:   "%* %e.%*",
			},
			{
				Name:        "Простой релиз с группой",
				FilePattern: "[%g] %t - %e %*",
			},
		},
		MediaExtensions{
			Video:     []string{"mkv", ".mp4", "avi"},
			Audio:     []string{".mka", "aac", "flac"},
			Subtitles: []string{".ass", "srt", "vtt"},
		},
		DefaultAnimeExtrasRules(),
	)
}

func TestAnimeParser_DefaultsAndConfig(t *testing.T) {
	t.Parallel()

	defaults := DefaultAnimeExtrasRules()
	require.Equal(t, []string{
		"extra", "extras", "bonus", "bonuses", "special", "specials", "sp",
		"ncop", "nced", "creditless",
	}, defaults.Directories)
	require.Equal(t, []string{
		"ncop", "nced", "nc avant", "nc b-part", "creditless", "textless",
		"clean op", "clean ed", "clean opening", "clean ending",
	}, defaults.Markers)

	strategies := []ParseStrategy{
		{Name: "S1", FilePattern: "%t - %e.%*"},
	}
	ext := MediaExtensions{Video: []string{"MKV"}, Audio: []string{"MKA"}, Subtitles: []string{"ASS"}}
	customExtras := AnimeExtrasRules{
		Directories: []string{" Omake "},
		Markers:     []string{" PV "},
	}

	parser := NewAnimeParser(strategies, ext, customExtras)

	// Mutating inputs after construction must not affect parser state.
	strategies[0].FilePattern = "mutated"
	ext.Video[0] = "avi"
	customExtras.Directories[0] = "mutated"

	require.Equal(t, "%t - %e.%*", parser.DefaultAnimePattern())
	require.Equal(t, []ParseStrategy{{Name: "S1", FilePattern: "%t - %e.%*"}}, parser.Strategies())
	require.Equal(t, MediaExtensions{
		Video:     []string{".mkv"},
		Audio:     []string{".mka"},
		Subtitles: []string{".ass"},
	}, parser.Extensions())
	require.Equal(t, AnimeExtrasRules{
		Directories: []string{"omake"},
		Markers:     []string{"pv"},
	}, parser.ExtrasRules())

	emptyParser := NewAnimeParser(nil, MediaExtensions{}, AnimeExtrasRules{})
	require.Equal(t, "%* S%s ep.%e%*", emptyParser.DefaultAnimePattern())
	require.Empty(t, emptyParser.ExtrasRules().Directories)
	require.Empty(t, emptyParser.ExtrasRules().Markers)

	placeholders := SupportedAnimePlaceholders()
	tokens := make([]string, 0, len(placeholders))
	for _, doc := range placeholders {
		tokens = append(tokens, doc.Token)
		require.NotEmpty(t, doc.Description)
	}
	require.Equal(t, []string{"%t", "%s", "%e", "%g", "%v", "%*"}, tokens)
}

func TestAnimeParser_ClassifyAnimeFiles(t *testing.T) {
	t.Parallel()

	t.Run("classifies videos, tracks, bonuses, poster, fonts and non-media", func(t *testing.T) {
		t.Parallel()

		parser := testAnimeParser()
		classified := parser.ClassifyAnimeFiles([]string{
			"Show TV-1/Show S1 ep.01.MKV",
			"Show TV-1/Show S1 ep.01 creditless OP.mkv",
			"Show TV-1/Bonus/PV1.mp4",
			"Show TV-1/Specials/OVA.mkv",
			"Show TV-1/Special Effects/Show S1 ep.02.mkv",
			"Show TV-1/RUS Sound/[AniPlague]/Show S1 ep.01.AniPlague.mka",
			"Show TV-1/RUS Sound/[AniPlague]/Show S1 ep.01 NCOP01.AniPlague.mka",
			"Show TV-1/RUS Sound/[AniPlague]/NC_AVANT_01.mka",
			"Show TV-1/RUS Subs/[Cafesubs]/Show S1 ep.01 Clean.ED.ass",
			"Show TV-1/RUS Subs/[Cafesubs]/Show S1 ep.01 NC B-PART.ass",
			"Show TV-1/RUS Subs/[Cafesubs]/Show S1 ep.01 Operation.ass",
			"Show TV-1/RUS Subs/[Cafesubs]/Show S1 ep.01 Credits.ass",
			"Show TV-1/z/Poster.PNG",
			"Show TV-1/a/poster.jpg",
			"Show TV-1/cover.jpg",
			"Show TV-1/Fonts/z_font.OTF",
			"Show TV-1/Fonts/a_font.ttf",
			"Show TV-1/readme.txt",
			"Show TV-1/checksums.sfv",
		})

		require.Equal(t, []string{
			"Show TV-1/Show S1 ep.01.MKV",
			"Show TV-1/Special Effects/Show S1 ep.02.mkv",
		}, classified.VideoFiles)
		require.Equal(t, []string{
			"Show TV-1/RUS Sound/[AniPlague]/Show S1 ep.01.AniPlague.mka",
		}, classified.AudioFiles)
		require.Equal(t, []string{
			"Show TV-1/RUS Subs/[Cafesubs]/Show S1 ep.01 Operation.ass",
			"Show TV-1/RUS Subs/[Cafesubs]/Show S1 ep.01 Credits.ass",
		}, classified.SubtitleFiles)
		require.Equal(t, []string{
			"Show TV-1/Show S1 ep.01 creditless OP.mkv",
			"Show TV-1/Bonus/PV1.mp4",
			"Show TV-1/Specials/OVA.mkv",
		}, classified.ExtraVideos)
		require.Equal(t, []string{
			"Show TV-1/RUS Sound/[AniPlague]/Show S1 ep.01 NCOP01.AniPlague.mka",
			"Show TV-1/RUS Sound/[AniPlague]/NC_AVANT_01.mka",
			"Show TV-1/RUS Subs/[Cafesubs]/Show S1 ep.01 Clean.ED.ass",
			"Show TV-1/RUS Subs/[Cafesubs]/Show S1 ep.01 NC B-PART.ass",
		}, classified.ExtraTracks)
		require.Equal(t, "Show TV-1/a/poster.jpg", classified.PosterFile)
		require.Equal(t, []string{
			"Show TV-1/Fonts/a_font.ttf",
			"Show TV-1/Fonts/z_font.OTF",
		}, classified.FontFiles)
		require.Equal(t, []string{
			"Show TV-1/z/Poster.PNG",
			"Show TV-1/cover.jpg",
			"Show TV-1/readme.txt",
			"Show TV-1/checksums.sfv",
		}, classified.NonMediaFiles)
	})

	t.Run("does not treat common root folder name as extra directory", func(t *testing.T) {
		t.Parallel()

		parser := testAnimeParser()
		classified := parser.ClassifyAnimeFiles([]string{
			"Special/Show S1 ep.01.mkv",
			"Special/RUS Subs/[Cafesubs]/Show S1 ep.01.ass",
		})

		require.Equal(t, []string{"Special/Show S1 ep.01.mkv"}, classified.VideoFiles)
		require.Equal(t, []string{"Special/RUS Subs/[Cafesubs]/Show S1 ep.01.ass"}, classified.SubtitleFiles)
		require.Empty(t, classified.ExtraVideos)
		require.Empty(t, classified.ExtraTracks)
	})

	t.Run("respects explicit empty extras rules", func(t *testing.T) {
		t.Parallel()

		parser := NewAnimeParser(
			nil,
			MediaExtensions{Video: []string{"mkv"}, Audio: []string{"mka"}, Subtitles: []string{"ass"}},
			AnimeExtrasRules{Directories: []string{}, Markers: []string{}},
		)
		classified := parser.ClassifyAnimeFiles([]string{
			"Show/Bonus/NCOP01.mkv",
			"Show/creditless.ass",
		})

		require.Equal(t, []string{"Show/Bonus/NCOP01.mkv"}, classified.VideoFiles)
		require.Equal(t, []string{"Show/creditless.ass"}, classified.SubtitleFiles)
		require.Empty(t, classified.ExtraVideos)
		require.Empty(t, classified.ExtraTracks)
	})

	t.Run("custom marker uses token boundaries", func(t *testing.T) {
		t.Parallel()

		parser := NewAnimeParser(
			nil,
			MediaExtensions{Video: []string{"mkv"}},
			AnimeExtrasRules{Directories: []string{"omake"}, Markers: []string{"pv", "op"}},
		)
		classified := parser.ClassifyAnimeFiles([]string{
			"Show/Omake/Trailer.mkv",
			"Show/Show - PV01.mkv",
			"Show/Show - Operation 01.mkv",
			"Show/Show - 1080p.mkv",
		})

		require.Equal(t, []string{
			"Show/Show - Operation 01.mkv",
			"Show/Show - 1080p.mkv",
		}, classified.VideoFiles)
		require.Equal(t, []string{
			"Show/Omake/Trailer.mkv",
			"Show/Show - PV01.mkv",
		}, classified.ExtraVideos)
	})
}

func TestAnimeParser_ParseFixture_MultiFolder(t *testing.T) {
	t.Parallel()

	v := viper.New()
	v.SetConfigType("toml")
	require.NoError(t, v.ReadConfig(bytes.NewReader(animeFixturesTOML)))

	var ff animeFixtureFile
	require.NoError(t, v.Unmarshal(&ff))
	require.NotEmpty(t, ff.Fixtures)

	fixture := ff.Fixtures[0]
	parser := testAnimeParser()

	for _, withRootPrefix := range []bool{false, true} {
		name := "without_root_prefix"
		files := append([]string(nil), fixture.Files...)
		torrentName := fixture.TorrentName
		if withRootPrefix {
			name = "with_root_prefix"
			torrentName = "ignored-when-common-root-exists"
			for i, f := range files {
				files[i] = fixture.RootFolder + "/" + f
			}
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			classified := parser.ClassifyAnimeFiles(files)
			require.Len(t, classified.VideoFiles, 3)
			require.Len(t, classified.ExtraVideos, 1)
			require.Len(t, classified.AudioFiles, 6)
			require.Len(t, classified.SubtitleFiles, 4)
			require.Len(t, classified.ExtraTracks, 4)

			outcome := parser.ParseAnimeWithStrategies(classified, torrentName)
			require.Equal(t, "Многопапочный релиз с внешними дорожками", outcome.MatchedStrategyName)
			require.Equal(t, "%* S%s ep.%e%*", outcome.MatchedPattern)
			require.False(t, outcome.MissingEpisodeToken)
			require.Empty(t, outcome.UnrecognizedMedia)
			require.Len(t, outcome.MatchedVideos, 3)
			require.Len(t, outcome.MatchedAudio, 6)
			require.Len(t, outcome.MatchedSubtitles, 4)

			require.Equal(t, fixture.Expected.Title, outcome.MatchedVideos[0].Title)
			require.Equal(t, fixture.Expected.Season, outcome.MatchedVideos[0].Season)
			require.Equal(t, fixture.Expected.Episode, outcome.MatchedVideos[0].Episode)
			require.Equal(t, 1, outcome.MatchedVideos[0].EpisodeNum)

			audioGroups := make(map[string]int)
			for _, tr := range outcome.MatchedAudio {
				audioGroups[tr.GroupName]++
				require.Equal(t, "ru", tr.Language)
			}
			require.Equal(t, map[string]int{
				"VoiceOne": 2,
				"VoiceTwo": 4,
			}, audioGroups)

			subGroups := make(map[string]int)
			for _, tr := range outcome.MatchedSubtitles {
				subGroups[tr.GroupName]++
				require.Equal(t, "ru", tr.Language)
			}
			require.Equal(t, map[string]int{
				"SubOne": 3,
				"SubTwo": 1,
			}, subGroups)
		})
	}
}

func TestAnimeParser_ParseAnimeWithStrategies_StrictAndFallback(t *testing.T) {
	t.Parallel()

	parser := testAnimeParser()

	t.Run("does not silently retry other strategies for unmatched tracks", func(t *testing.T) {
		t.Parallel()

		classified := parser.ClassifyAnimeFiles([]string{
			"Frieren TV-1/Frieren S1 ep.01.mkv",
			"Frieren TV-1/RUS Sound/[AniLibria]/Frieren S1 ep.01.mka",
			"Frieren TV-1/RUS Subs/[Subs]/Frieren TV-1 02.ass",
		})
		outcome := parser.ParseAnimeWithStrategies(classified, "")

		require.Equal(t, "Многопапочный релиз с внешними дорожками", outcome.MatchedStrategyName)
		require.Equal(t, "%* S%s ep.%e%*", outcome.MatchedPattern)
		require.Len(t, outcome.MatchedVideos, 1)
		require.Len(t, outcome.MatchedAudio, 1)
		require.Empty(t, outcome.MatchedSubtitles)
		require.Equal(t, []string{
			"Frieren TV-1/RUS Subs/[Subs]/Frieren TV-1 02.ass",
		}, outcome.UnrecognizedMedia)
	})

	t.Run("falls back to lower-priority strategy when higher ones do not match any video", func(t *testing.T) {
		t.Parallel()

		classified := parser.ClassifyAnimeFiles([]string{
			"[SubsPlease] Frieren - 01 (1080p).mkv",
			"Subs/[SubsPlease]/[SubsPlease] Frieren - 01 (1080p).ass",
		})
		outcome := parser.ParseAnimeWithStrategies(classified, "Random Torrent Name")

		require.Equal(t, "Простой релиз с группой", outcome.MatchedStrategyName)
		require.Equal(t, "[%g] %t - %e %*", outcome.MatchedPattern)
		require.Len(t, outcome.MatchedVideos, 1)
		require.Equal(t, "Frieren", outcome.MatchedVideos[0].Title)
		require.Equal(t, 1, outcome.MatchedVideos[0].EpisodeNum)
		require.Equal(t, "SubsPlease", outcome.MatchedVideos[0].GroupName)
		require.Len(t, outcome.MatchedSubtitles, 1)
		require.Equal(t, "SubsPlease", outcome.MatchedSubtitles[0].GroupName)
		require.Empty(t, outcome.UnrecognizedMedia)
	})

	t.Run("returns unrecognized when no strategy matches any video", func(t *testing.T) {
		t.Parallel()

		classified := parser.ClassifyAnimeFiles([]string{
			"Strange Release/video_one.mkv",
			"Strange Release/RUS Sound/[Team]/audio_one.mka",
		})
		outcome := parser.ParseAnimeWithStrategies(classified, "Strange Release")

		require.Empty(t, outcome.MatchedStrategyName)
		require.Empty(t, outcome.MatchedPattern)
		require.Empty(t, outcome.MatchedVideos)
		require.Empty(t, outcome.MatchedAudio)
		require.Empty(t, outcome.MatchedSubtitles)
		require.Equal(t, []string{
			"Strange Release/video_one.mkv",
			"Strange Release/RUS Sound/[Team]/audio_one.mka",
		}, outcome.UnrecognizedMedia)
	})
}

func TestAnimeParser_ParseAnimeWithPattern(t *testing.T) {
	t.Parallel()

	parser := testAnimeParser()
	classified := parser.ClassifyAnimeFiles([]string{
		"Show/Show - 01 [1080p].mkv",
		"Show/RUS Sound/(Studio)/Show - 01.mka",
		"Show/RUS Subs/[SubTeam]/unmatched.ass",
	})

	t.Run("rejects pattern without %e", func(t *testing.T) {
		t.Parallel()

		outcome := parser.ParseAnimeWithPattern(classified, "Show", "%t - S%s")
		require.True(t, outcome.MissingEpisodeToken)
		require.Empty(t, outcome.MatchedPattern)
		require.Empty(t, outcome.MatchedVideos)
		require.Len(t, outcome.UnrecognizedMedia, 3)
	})

	t.Run("applies manual pattern to videos and tracks strictly", func(t *testing.T) {
		t.Parallel()

		outcome := parser.ParseAnimeWithPattern(classified, "Show", "%t - %e%*")
		require.False(t, outcome.MissingEpisodeToken)
		require.Equal(t, "%t - %e%*", outcome.MatchedPattern)
		require.Len(t, outcome.MatchedVideos, 1)
		require.Equal(t, "Show", outcome.MatchedVideos[0].Title)
		require.Equal(t, 1, outcome.MatchedVideos[0].EpisodeNum)
		require.Len(t, outcome.MatchedAudio, 1)
		require.Equal(t, "Studio", outcome.MatchedAudio[0].GroupName)
		require.Equal(t, []string{"Show/RUS Subs/[SubTeam]/unmatched.ass"}, outcome.UnrecognizedMedia)
	})
}

func TestAnimeParser_GroupAndLanguageExtraction(t *testing.T) {
	t.Parallel()

	parser := NewAnimeParser(
		[]ParseStrategy{
			{Name: "Simple", FilePattern: "%t S%s ep.%e%*"},
			{Name: "WithGroup", FilePattern: "[%g] %t - %e.%*"},
		},
		MediaExtensions{Video: []string{"mkv"}, Audio: []string{"mka"}, Subtitles: []string{"ass"}},
		DefaultAnimeExtrasRules(),
	)

	classified := parser.ClassifyAnimeFiles([]string{
		"Root/Root S1 ep.01.mkv",
		"Root/RUS Sound/[AniDUB]/Sub/Root S1 ep.01.mka",
		"Root/ENG Subs/(Commie)/Root S1 ep.01.ass",
		"Root/JPN Sound/Root S1 ep.01.jpn.mka",
		"Root/Audio/Root S1 ep.01.StudioX.eng.mka",
		"Root/Subs/Root S1 ep.01.rus.ass",
		"Root/Subs/[ExplicitGroup] Root - 01.ass",
		"Root/Frieren S1 ep.01.Frieren.ass",
		"Root/Ninja S1 ep.01.ass",
	})

	// Test with "%* S%s ep.%e%*" via manual pattern for ep.01 items.
	outcome := parser.ParseAnimeWithPattern(classified, "Root", "%* S%s ep.%e%*")

	byPath := make(map[string]AnimeMediaMatch)
	for _, m := range outcome.MatchedAudio {
		byPath[m.Path] = m
	}
	for _, m := range outcome.MatchedSubtitles {
		byPath[m.Path] = m
	}

	require.Equal(t, AnimeMediaMatch{
		Path:       "Root/RUS Sound/[AniDUB]/Sub/Root S1 ep.01.mka",
		Season:     "1",
		SeasonNum:  1,
		HasSeason:  true,
		Episode:    "01",
		EpisodeNum: 1,
		GroupName:  "AniDUB",
		Language:   "ru",
	}, byPath["Root/RUS Sound/[AniDUB]/Sub/Root S1 ep.01.mka"])

	require.Equal(t, "Commie", byPath["Root/ENG Subs/(Commie)/Root S1 ep.01.ass"].GroupName)
	require.Equal(t, "en", byPath["Root/ENG Subs/(Commie)/Root S1 ep.01.ass"].Language)

	require.Equal(t, "Без группы", byPath["Root/JPN Sound/Root S1 ep.01.jpn.mka"].GroupName)
	require.Equal(t, "ja", byPath["Root/JPN Sound/Root S1 ep.01.jpn.mka"].Language)

	require.Equal(t, "StudioX", byPath["Root/Audio/Root S1 ep.01.StudioX.eng.mka"].GroupName)
	require.Equal(t, "en", byPath["Root/Audio/Root S1 ep.01.StudioX.eng.mka"].Language)

	require.Equal(t, "Без группы", byPath["Root/Subs/Root S1 ep.01.rus.ass"].GroupName)
	require.Equal(t, "ru", byPath["Root/Subs/Root S1 ep.01.rus.ass"].Language)

	// "Frieren" ends with "en" and "Ninja" ends with "ja" — must default to "ru" without false positives!
	require.Equal(t, "ru", byPath["Root/Frieren S1 ep.01.Frieren.ass"].Language)
	require.Equal(t, "ru", byPath["Root/Ninja S1 ep.01.ass"].Language)

	// Test %g capture priority over container/directory fallback.
	groupOutcome := parser.ParseAnimeWithPattern(classified, "Root", "[%g] %t - %e.%*")
	require.Len(t, groupOutcome.MatchedSubtitles, 1)
	require.Equal(t, "ExplicitGroup", groupOutcome.MatchedSubtitles[0].GroupName)

	// Container folder language ("RUS Subs") takes priority over video source tag ("JPN BDRip") in filename.
	bdripClassified := parser.ClassifyAnimeFiles([]string{
		"Show TV-1/Show (1080p JPN BDRip) ep.01.mkv",
		"Show TV-1/RUS Subs/[Team]/Show (1080p JPN BDRip) ep.01.ass",
	})
	bdripOutcome := parser.ParseAnimeWithPattern(bdripClassified, "Show TV-1", "%* ep.%e%*")
	require.Len(t, bdripOutcome.MatchedSubtitles, 1)
	require.Equal(t, "ru", bdripOutcome.MatchedSubtitles[0].Language)
}

func TestFormatAnimeTargetNames(t *testing.T) {
	t.Parallel()

	base, ok := FormatAnimeEpisodeBaseName("One Punch Man", "2", "1")
	require.True(t, ok)
	require.Equal(t, "One Punch Man - S02E01", base)

	baseSanitized, ok := FormatAnimeEpisodeBaseName("Fate/stay\\night", "01", "105")
	require.True(t, ok)
	require.Equal(t, "Fate stay night - S01E105", baseSanitized)

	reZeroBase, ok := FormatAnimeEpisodeBaseName("Re:Zero.. ", "1", "1")
	require.True(t, ok)
	require.Equal(t, "Re Zero - S01E01", reZeroBase)

	reZeroRemux, ok := FormatAnimeRemuxTargetName("Re:Zero", "1", "1")
	require.True(t, ok)
	require.Equal(t, "Re Zero - S01E01.mkv", reZeroRemux)

	reZeroTrack, ok := FormatAnimeTrackTargetName("Re:Zero", "1", "1", "ru", "Sub:Group*..", ".ass")
	require.True(t, ok)
	require.Equal(t, "Re Zero - S01E01.ru.Sub Group.ass", reZeroTrack)

	_, ok = FormatAnimeEpisodeBaseName(":::", "1", "1")
	require.False(t, ok)
	_, ok = FormatAnimeEpisodeBaseName("..", "1", "1")
	require.False(t, ok)

	_, ok = FormatAnimeEpisodeBaseName("   ", "1", "1")
	require.False(t, ok)
	_, ok = FormatAnimeEpisodeBaseName("Title", "", "1")
	require.False(t, ok)
	_, ok = FormatAnimeEpisodeBaseName("Title", "1", "SP")
	require.False(t, ok)

	remuxName, ok := FormatAnimeRemuxTargetName("One Punch Man", "2", "1")
	require.True(t, ok)
	require.Equal(t, "One Punch Man - S02E01.mkv", remuxName)

	_, ok = FormatAnimeRemuxTargetName("One Punch Man", "-1", "1")
	require.False(t, ok)

	trackName, ok := FormatAnimeTrackTargetName("One Punch Man", "2", "1", "ru", "AniPlague", "mka")
	require.True(t, ok)
	require.Equal(t, "One Punch Man - S02E01.ru.AniPlague.mka", trackName)

	trackDefaults, ok := FormatAnimeTrackTargetName("One Punch Man", "2", "1", "", "", ".ass")
	require.True(t, ok)
	require.Equal(t, "One Punch Man - S02E01.ru.Без группы.ass", trackDefaults)

	trackEn, ok := FormatAnimeTrackTargetName("One/Punch", "1", "12", "EN", "Commie/Subs", ".ass")
	require.True(t, ok)
	require.Equal(t, "One Punch - S01E12.en.Commie Subs.ass", trackEn)

	_, ok = FormatAnimeTrackTargetName("", "1", "1", "ru", "AniPlague", ".mka")
	require.False(t, ok)
}

func TestAnimeParser_ClassifyExtraTrack(t *testing.T) {
	t.Parallel()

	parser := testAnimeParser()
	classified := parser.ClassifyAnimeFiles([]string{
		"Show/Show S1 ep.01.mkv",
		"Show/RUS Sound/[SHIZA]/NCOP.mka",
		"Show/RUS Subs/[Crunchyroll]/Extras/NCED.ass",
		"Show/Extras/[AniLibria]/OP1.mka",
		"Show/Extras/NCOP.mka",
		"Show/Bonus/NCED.rus.ass",
		"Show/Extras/NCOP.CustomTeam.mka",
		"Show/Extras/NCOP1.mkv",
	})
	commonRoot := DetectAnimeCommonRoot(&classified)
	require.Equal(t, "Show", commonRoot)

	kind, group := parser.ClassifyExtraTrack("Show/RUS Sound/[SHIZA]/NCOP.mka", commonRoot)
	require.Equal(t, domain.AnimeTrackKindAudio, kind)
	require.Equal(t, "SHIZA", group)

	kind, group = parser.ClassifyExtraTrack("Show/RUS Subs/[Crunchyroll]/Extras/NCED.ass", commonRoot)
	require.Equal(t, domain.AnimeTrackKindSubtitles, kind)
	require.Equal(t, "Crunchyroll", group)

	kind, group = parser.ClassifyExtraTrack("Show/Extras/[AniLibria]/OP1.mka", commonRoot)
	require.Equal(t, domain.AnimeTrackKindAudio, kind)
	require.Equal(t, "AniLibria", group)

	kind, group = parser.ClassifyExtraTrack("Show/Extras/NCOP.mka", commonRoot)
	require.Equal(t, domain.AnimeTrackKindAudio, kind)
	require.Empty(t, group)

	kind, group = parser.ClassifyExtraTrack("Show/Bonus/NCED.rus.ass", commonRoot)
	require.Equal(t, domain.AnimeTrackKindSubtitles, kind)
	require.Empty(t, group)

	kind, group = parser.ClassifyExtraTrack("Show/Extras/NCOP.CustomTeam.mka", commonRoot)
	require.Equal(t, domain.AnimeTrackKindAudio, kind)
	require.Equal(t, "CustomTeam", group)

	kind, group = parser.ClassifyExtraTrack("Show/Extras/NCOP1.mkv", commonRoot)
	require.Empty(t, kind)
	require.Empty(t, group)
}

func TestExtractMetadata_EpisodeVersionSuffix(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		input     string
		mask      string
		wantOK    bool
		wantTitle string
		wantEp    string
	}{
		{
			name:      "dash pattern with v2 revision suffix",
			input:     "[rip-team] Beta Show - 08v2 [720p][Multiple Subtitle].mkv",
			mask:      "[%*] %t - %e %*",
			wantOK:    true,
			wantTitle: "Beta Show",
			wantEp:    "08",
		},
		{
			name:      "dash pattern with uppercase V3 revision suffix",
			input:     "[rip-team] Beta Show - 12V3 [720p].mkv",
			mask:      "[%*] %t - %e %*",
			wantOK:    true,
			wantTitle: "Beta Show",
			wantEp:    "12",
		},
		{
			name:      "series SxxExx with v2 revision before dot",
			input:     "Show.S01E05v2.1080p.mkv",
			mask:      "%t.S%sE%e.%*",
			wantOK:    true,
			wantTitle: "Show",
			wantEp:    "05",
		},
		{
			name:   "rejects resolution 1080p as episode when space follows",
			input:  "[rip-team] Beta Show - 1080p [Multiple Subtitle].mkv",
			mask:   "[%*] %t - %e %*",
			wantOK: false,
		},
		{
			name:   "rejects non-version suffix after digits",
			input:  "[rip-team] Show - 08part2 [720p].mkv",
			mask:   "[%*] %t - %e %*",
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			meta, _, ok := ExtractMetadata(tc.input, tc.mask)
			require.Equal(t, tc.wantOK, ok)
			if !tc.wantOK {
				return
			}
			require.Equal(t, tc.wantTitle, meta["title"])
			require.Equal(t, tc.wantEp, meta["episode"])
		})
	}
}

func TestAnimeParser_ParseRealWorldFixtures(t *testing.T) {
	t.Parallel()

	v := viper.New()
	v.SetConfigType("toml")
	require.NoError(t, v.ReadConfig(bytes.NewReader(animeFixturesTOML)))

	var ff animeFixtureFile
	require.NoError(t, v.Unmarshal(&ff))
	require.GreaterOrEqual(t, len(ff.Fixtures), 3)

	parser := NewAnimeParser(
		[]ParseStrategy{
			{
				Name:        "Сезон и серия (S<сезон> ep.<серия>) с тегом в начале",
				FilePattern: "[%*]%t S%s ep.%e%*",
			},
			{
				Name:        "Сезон и серия (S<сезон> ep.<серия>)",
				FilePattern: "%t S%s ep.%e%*",
			},
			{
				Name:        "Серия через дефис с тегом в начале",
				FilePattern: "[%*] %t - %e %*",
			},
			{
				Name:        "Серия через дефис",
				FilePattern: "%t - %e %*",
			},
			{
				Name:          "Сизон пак с папкой TV-сезона",
				FolderPattern: "%t TV-%s",
				FilePattern:   "%* %e.%*",
			},
		},
		MediaExtensions{
			Video:     []string{"mkv", "mp4", "avi", "mov"},
			Audio:     []string{"mka", "mp3", "aac", "flac", "m4a", "ogg"},
			Subtitles: []string{"ass", "srt", "vtt"},
		},
		DefaultAnimeExtrasRules(),
	)

	t.Run("alpha_show_s2_with_leading_tag_and_non_tv_folder", func(t *testing.T) {
		t.Parallel()

		fx := ff.Fixtures[1]
		files := make([]string, len(fx.Files))
		for i, f := range fx.Files {
			files[i] = fx.RootFolder + "/" + f
		}

		classified := parser.ClassifyAnimeFiles(files)
		require.Len(t, classified.VideoFiles, 2)
		require.Len(t, classified.ExtraVideos, 2)

		outcome := parser.ParseAnimeWithStrategies(classified, fx.TorrentName)
		require.Equal(t, "[%*]%t S%s ep.%e%*", outcome.MatchedPattern)
		require.Empty(t, outcome.UnrecognizedMedia)
		require.Len(t, outcome.MatchedVideos, 2)
		require.Len(t, outcome.MatchedAudio, 4)
		require.Len(t, outcome.MatchedSubtitles, 6)
		require.Equal(t, fx.Expected.Title, outcome.MatchedVideos[0].Title)
		require.Equal(t, fx.Expected.Season, outcome.MatchedVideos[0].Season)
		require.Equal(t, fx.Expected.Episode, outcome.MatchedVideos[0].Episode)

		audioGroups := make(map[string]int)
		for _, tr := range outcome.MatchedAudio {
			audioGroups[tr.GroupName]++
		}
		require.Equal(t, map[string]int{
			"VoiceOne": 2,
			"VoiceTwo": 2,
		}, audioGroups)
	})

	t.Run("beta_show_with_v2_revision_end_tag_and_ogg_audio", func(t *testing.T) {
		t.Parallel()

		fx := ff.Fixtures[2]
		files := make([]string, len(fx.Files))
		for i, f := range fx.Files {
			files[i] = fx.RootFolder + "/" + f
		}

		classified := parser.ClassifyAnimeFiles(files)
		require.Len(t, classified.VideoFiles, 3)
		require.Len(t, classified.AudioFiles, 3)
		require.Len(t, classified.SubtitleFiles, 6)
		require.Len(t, classified.FontFiles, 2)
		require.Empty(t, classified.NonMediaFiles)

		outcome := parser.ParseAnimeWithStrategies(classified, fx.TorrentName)
		require.Equal(t, "[%*] %t - %e %*", outcome.MatchedPattern)
		require.Empty(t, outcome.UnrecognizedMedia)
		require.Len(t, outcome.MatchedVideos, 3)
		require.Equal(t, fx.Expected.Title, outcome.MatchedVideos[0].Title)
		require.Equal(t, []int{1, 8, 26}, []int{
			outcome.MatchedVideos[0].EpisodeNum,
			outcome.MatchedVideos[1].EpisodeNum,
			outcome.MatchedVideos[2].EpisodeNum,
		})

		audioGroups := make(map[string]int)
		for _, tr := range outcome.MatchedAudio {
			audioGroups[tr.GroupName]++
		}
		require.Equal(t, map[string]int{"Sound TeamC": 3}, audioGroups)

		subGroups := make(map[string]int)
		for _, tr := range outcome.MatchedSubtitles {
			subGroups[tr.GroupName]++
		}
		require.Equal(t, map[string]int{
			"Sub TeamA": 3,
			"Sub TeamB": 3,
		}, subGroups)
	})
}

func TestAnimeParser_SpaceSeparatedEpisodeAndSPExtras(t *testing.T) {
	t.Parallel()

	parser := NewAnimeParser(
		[]ParseStrategy{
			{Name: "Серия через дефис с тегом в начале", FilePattern: "[%*] %t - %e %*"},
			{Name: "Серия через пробел перед тегом качества", FilePattern: "[%*] %t %e [%*]"},
		},
		MediaExtensions{
			Video:     []string{"mkv", "mp4"},
			Audio:     []string{"mka"},
			Subtitles: []string{"ass"},
		},
		DefaultAnimeExtrasRules(),
	)

	root := "[Beatrice-Raws] Tensei Shitara Slime Datta Ken [BDRip 1920x1080 HEVC FLAC]_rev"
	files := []string{
		root + "/[Beatrice-Raws] Tensei Shitara Slime Datta Ken 01 [BDRip 1920x1080 HEVC FLAC].mkv",
		root + "/RUS Sound/AniLibria/[Beatrice-Raws] Tensei Shitara Slime Datta Ken 01 [BDRip 1920x1080 HEVC FLAC].AniLibria.mka",
		root + "/ENG Subs/[Beatrice-Raws] Tensei Shitara Slime Datta Ken 01 [BDRip 1920x1080 HEVC FLAC].Asakura.ass",
		root + "/SP/[Beatrice-Raws] Tensei Shitara Slime Datta Ken SP Veldora Nikki [BDRip 1920x1080 HEVC FLAC].mkv",
		root + "/SP/RUS Sound/AniLibria/[Beatrice-Raws] Tensei Shitara Slime Datta Ken SP Veldora Nikki [BDRip 1920x1080 HEVC FLAC].AniLibria.mka",
		root + "/SP/ENG Subs/[Beatrice-Raws] Tensei Shitara Slime Datta Ken SP Veldora Nikki [BDRip 1920x1080 HEVC FLAC].Asakura.ass",
		root + "/NC/[Beatrice-Raws] Tensei Shitara Slime Datta Ken (Creditless ED1) [BDRip 1920x1080 HEVC FLAC].mkv",
	}

	classified := parser.ClassifyAnimeFiles(files)
	require.Len(t, classified.VideoFiles, 1)
	require.Len(t, classified.AudioFiles, 1)
	require.Len(t, classified.SubtitleFiles, 1)
	require.Len(t, classified.ExtraVideos, 2)
	require.Len(t, classified.ExtraTracks, 2)

	outcome := parser.ParseAnimeWithStrategies(classified, root)
	require.Equal(t, "[%*] %t %e [%*]", outcome.MatchedPattern)
	require.Empty(t, outcome.UnrecognizedMedia)
	require.Len(t, outcome.MatchedVideos, 1)
	require.Equal(t, "Tensei Shitara Slime Datta Ken", outcome.MatchedVideos[0].Title)
	require.Equal(t, "01", outcome.MatchedVideos[0].Episode)
	require.Equal(t, 1, outcome.MatchedVideos[0].EpisodeNum)
	require.Len(t, outcome.MatchedAudio, 1)
	require.Equal(t, "AniLibria", outcome.MatchedAudio[0].GroupName)
	require.Len(t, outcome.MatchedSubtitles, 1)
	require.Equal(t, "Asakura", outcome.MatchedSubtitles[0].GroupName)
	require.Equal(t, "en", outcome.MatchedSubtitles[0].Language)

	// Verify numeric title is preserved when %e is anchored before [%*].
	meta, _, ok := ExtractMetadata("[Beatrice-Raws] Mob Psycho 100 01 [BDRip 1920x1080 HEVC FLAC].mkv", "[%*] %t %e [%*]")
	require.True(t, ok)
	require.Equal(t, "Mob Psycho 100", meta["title"])
	require.Equal(t, "01", meta["episode"])

	// Verify bonus names without episode numbers do not match.
	_, _, spMatched := ExtractMetadata("[Beatrice-Raws] Tensei Shitara Slime Datta Ken SP Veldora Nikki [BDRip 1920x1080 HEVC FLAC].mkv", "[%*] %t %e [%*]")
	require.False(t, spMatched)
	_, _, edMatched := ExtractMetadata("[Beatrice-Raws] Tensei Shitara Slime Datta Ken (Creditless ED1) [BDRip 1920x1080 HEVC FLAC].mkv", "[%*] %t %e [%*]")
	require.False(t, edMatched)
}
