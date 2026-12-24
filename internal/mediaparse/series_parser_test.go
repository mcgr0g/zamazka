package mediaparse

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func testSeriesParser() *SeriesParser {
	return NewSeriesParser(
		[]ParseStrategy{
			{
				Name:          "Серия онгоинга без корневой папки",
				HasRootFolder: false,
				FilePattern:   "%t.S%sE%e.%*",
			},
			{
				Name:          "Стандартный сизон пак для аниме последних лет",
				HasRootFolder: true,
				FolderPattern: "%t s%s",
				FilePattern:   "%t TV-%s %e.%*",
			},
			{
				Name:          "Сизон пак с альтернативным разделителем",
				HasRootFolder: true,
				FolderPattern: "%t TV-%s",
				FilePattern:   "%* %e.%*",
			},
		},
		MediaExtensions{
			Video:     []string{".mkv", "mp4", "avi"},
			Audio:     []string{".mka", ".ac3", "flac"},
			Subtitles: []string{".srt", ".ass"},
		},
	)
}

func TestSeriesParser_ClassifyFiles(t *testing.T) {
	t.Parallel()

	parser := testSeriesParser()
	classified := parser.ClassifyFiles([]string{
		"Show s1/Show TV-1 01.MKV",
		"Show s1/Extras/Preview.mp4",
		"Show s1/Subs/rus.ass",
		"Show s1/Audio/rus.mka",
		"Show s1/readme.txt",
		"Show s1/poster.jpg",
		"Show s1/info.nfo",
		"Show s1/checksums.sfv",
	})

	require.Equal(t, []string{
		"Show s1/Show TV-1 01.MKV",
		"Show s1/Extras/Preview.mp4",
	}, classified.VideoFiles)
	require.Equal(t, []string{
		"Show s1/Subs/rus.ass",
		"Show s1/Audio/rus.mka",
	}, classified.AuxiliaryMedia)
	require.Equal(t, []string{
		"Show s1/readme.txt",
		"Show s1/poster.jpg",
		"Show s1/info.nfo",
		"Show s1/checksums.sfv",
	}, classified.NonMediaFiles)
}

func TestSeriesParser_ParseSeriesWithStrategies(t *testing.T) {
	t.Parallel()

	parser := testSeriesParser()

	t.Run("ongoing single episode without root folder", func(t *testing.T) {
		t.Parallel()

		outcome := parser.ParseSeriesWithStrategies([]string{
			"Stranger.Things.S05E05.1080p.WEB-DL.mkv",
		})

		require.Equal(t, "Серия онгоинга без корневой папки", outcome.MatchedStrategyName)
		require.Equal(t, "%t.S%sE%e.%*", outcome.MatchedPattern)
		require.False(t, outcome.MissingEpisodeToken)
		require.Empty(t, outcome.UnrecognizedVideos)
		require.Equal(t, []SeriesVideoMatch{
			{
				Path:       "Stranger.Things.S05E05.1080p.WEB-DL.mkv",
				Title:      "Stranger Things",
				Season:     "05",
				SeasonNum:  5,
				HasSeason:  true,
				Episode:    "05",
				EpisodeNum: 5,
			},
		}, outcome.MatchedVideos)
	})

	t.Run("season pack strategy 2 with root folder", func(t *testing.T) {
		t.Parallel()

		outcome := parser.ParseSeriesWithStrategies([]string{
			"Tate no Yuusha no Nariagari s4/Tate no Yuusha no Nariagari TV-4 01.mkv",
			"Tate no Yuusha no Nariagari s4/Tate no Yuusha no Nariagari TV-4 02.mkv",
		})

		require.Equal(t, "Стандартный сизон пак для аниме последних лет", outcome.MatchedStrategyName)
		require.Equal(t, "%t TV-%s %e.%*", outcome.MatchedPattern)
		require.Empty(t, outcome.UnrecognizedVideos)
		require.Equal(t, []SeriesVideoMatch{
			{
				Path:       "Tate no Yuusha no Nariagari s4/Tate no Yuusha no Nariagari TV-4 01.mkv",
				Title:      "Tate no Yuusha no Nariagari",
				Season:     "4",
				SeasonNum:  4,
				HasSeason:  true,
				Episode:    "01",
				EpisodeNum: 1,
			},
			{
				Path:       "Tate no Yuusha no Nariagari s4/Tate no Yuusha no Nariagari TV-4 02.mkv",
				Title:      "Tate no Yuusha no Nariagari",
				Season:     "4",
				SeasonNum:  4,
				HasSeason:  true,
				Episode:    "02",
				EpisodeNum: 2,
			},
		}, outcome.MatchedVideos)
	})

	t.Run("anime season pack strategy 3 merges folder title and season with file episode", func(t *testing.T) {
		t.Parallel()

		outcome := parser.ParseSeriesWithStrategies([]string{
			"Kusuriya no Hitorigoto TV-2/Kusuriya no Hitorigoto TV-2 01.mkv",
			"Kusuriya no Hitorigoto TV-2/Subfolder/Kusuriya no Hitorigoto TV-2 02.mkv",
		})

		require.Equal(t, "Сизон пак с альтернативным разделителем", outcome.MatchedStrategyName)
		require.Equal(t, "%* %e.%*", outcome.MatchedPattern)
		require.Empty(t, outcome.UnrecognizedVideos)
		require.Equal(t, []SeriesVideoMatch{
			{
				Path:       "Kusuriya no Hitorigoto TV-2/Kusuriya no Hitorigoto TV-2 01.mkv",
				Title:      "Kusuriya no Hitorigoto",
				Season:     "2",
				SeasonNum:  2,
				HasSeason:  true,
				Episode:    "01",
				EpisodeNum: 1,
			},
			{
				Path:       "Kusuriya no Hitorigoto TV-2/Subfolder/Kusuriya no Hitorigoto TV-2 02.mkv",
				Title:      "Kusuriya no Hitorigoto",
				Season:     "2",
				SeasonNum:  2,
				HasSeason:  true,
				Episode:    "02",
				EpisodeNum: 2,
			},
		}, outcome.MatchedVideos)
	})

	t.Run("rejects strategy 3 when root folder does not match folder_pattern", func(t *testing.T) {
		t.Parallel()

		outcome := parser.ParseSeriesWithStrategies([]string{
			"Some Random Release/Episode 01.mkv",
			"Some Random Release/Episode 02.mkv",
		})

		require.Empty(t, outcome.MatchedStrategyName)
		require.Empty(t, outcome.MatchedPattern)
		require.Empty(t, outcome.MatchedVideos)
		require.Equal(t, []string{
			"Some Random Release/Episode 01.mkv",
			"Some Random Release/Episode 02.mkv",
		}, outcome.UnrecognizedVideos)
	})

	t.Run("rejects root-folder strategy when video files have no common root", func(t *testing.T) {
		t.Parallel()

		outcome := parser.ParseSeriesWithStrategies([]string{
			"Kusuriya no Hitorigoto TV-2 01.mkv",
		})

		require.Empty(t, outcome.MatchedStrategyName)
		require.Empty(t, outcome.MatchedVideos)
		require.Equal(t, []string{"Kusuriya no Hitorigoto TV-2 01.mkv"}, outcome.UnrecognizedVideos)
	})

	t.Run("separates matched and unrecognized videos within winning strategy", func(t *testing.T) {
		t.Parallel()

		outcome := parser.ParseSeriesWithStrategies([]string{
			"Show.S01E01.1080p.mkv",
			"NCOP01.mkv",
		})

		require.Equal(t, "Серия онгоинга без корневой папки", outcome.MatchedStrategyName)
		require.Len(t, outcome.MatchedVideos, 1)
		require.Equal(t, []string{"NCOP01.mkv"}, outcome.UnrecognizedVideos)
	})
}

func TestSeriesParser_ParseSeriesWithPattern_AndDefaults(t *testing.T) {
	t.Parallel()

	parser := testSeriesParser()
	require.Equal(t, "%t.S%sE%e.%*", parser.DefaultSeriesPattern())
	require.NotEmpty(t, SupportedSeriesPlaceholders())

	emptyParser := NewSeriesParser(nil, MediaExtensions{})
	require.Equal(t, "%t.S%sE%e.%*", emptyParser.DefaultSeriesPattern())

	t.Run("manual pattern with extension wildcard", func(t *testing.T) {
		t.Parallel()

		outcome := parser.ParseSeriesWithPattern(
			[]string{
				"My Show/My Show - S02E03 - 1080p.mkv",
				"My Show/OP.mkv",
			},
			"%t - S%sE%e - %*",
		)

		require.False(t, outcome.MissingEpisodeToken)
		require.Equal(t, "%t - S%sE%e - %*", outcome.MatchedPattern)
		require.Equal(t, []SeriesVideoMatch{
			{
				Path:       "My Show/My Show - S02E03 - 1080p.mkv",
				Title:      "My Show",
				Season:     "02",
				SeasonNum:  2,
				HasSeason:  true,
				Episode:    "03",
				EpisodeNum: 3,
			},
		}, outcome.MatchedVideos)
		require.Equal(t, []string{"My Show/OP.mkv"}, outcome.UnrecognizedVideos)
	})

	t.Run("manual pattern with explicit .%* matches extension", func(t *testing.T) {
		t.Parallel()

		outcome := parser.ParseSeriesWithPattern(
			[]string{"Frieren 01.mkv", "Frieren 02.mkv"},
			"%t %e.%*",
		)

		require.False(t, outcome.MissingEpisodeToken)
		require.Equal(t, "%t %e.%*", outcome.MatchedPattern)
		require.Len(t, outcome.MatchedVideos, 2)
		require.Equal(t, "Frieren", outcome.MatchedVideos[0].Title)
		require.Equal(t, "01", outcome.MatchedVideos[0].Episode)
		require.Equal(t, 1, outcome.MatchedVideos[0].EpisodeNum)
		require.False(t, outcome.MatchedVideos[0].HasSeason)
	})

	t.Run("manual pattern without %e sets MissingEpisodeToken", func(t *testing.T) {
		t.Parallel()

		outcome := parser.ParseSeriesWithPattern(
			[]string{"Show.S01E01.mkv"},
			"%t.S%s.%*",
		)

		require.True(t, outcome.MissingEpisodeToken)
		require.Empty(t, outcome.MatchedPattern)
		require.Empty(t, outcome.MatchedVideos)
		require.Equal(t, []string{"Show.S01E01.mkv"}, outcome.UnrecognizedVideos)
	})
}

func TestFormatSeriesTargetName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		title   string
		season  string
		episode string
		ext     string
		want    string
		wantOK  bool
	}{
		{
			name:    "zero-pads single digit season and episode",
			title:   "Tate no Yuusha no Nariagari",
			season:  "4",
			episode: "1",
			ext:     ".mkv",
			want:    "Tate no Yuusha no Nariagari - S04E01.mkv",
			wantOK:  true,
		},
		{
			name:    "preserves three-digit episode",
			title:   "One Piece",
			season:  "5",
			episode: "105",
			ext:     "mp4",
			want:    "One Piece - S05E105.mp4",
			wantOK:  true,
		},
		{
			name:    "sanitizes path separators and forbidden chars in title",
			title:   "Re:Zero / Life..",
			season:  "01",
			episode: "12",
			ext:     ".mkv",
			want:    "Re Zero Life - S01E12.mkv",
			wantOK:  true,
		},
		{
			name:    "fails on forbidden-only title",
			title:   ":::",
			season:  "01",
			episode: "12",
			ext:     ".mkv",
			want:    "",
			wantOK:  false,
		},
		{
			name:    "fails on empty title",
			title:   "   ",
			season:  "1",
			episode: "1",
			ext:     ".mkv",
			want:    "",
			wantOK:  false,
		},
		{
			name:    "fails on empty season",
			title:   "Frieren",
			season:  "",
			episode: "1",
			ext:     ".mkv",
			want:    "",
			wantOK:  false,
		},
		{
			name:    "fails on non-numeric episode",
			title:   "Frieren",
			season:  "1",
			episode: "SP1",
			ext:     ".mkv",
			want:    "",
			wantOK:  false,
		},
		{
			name:    "fails on negative season",
			title:   "Frieren",
			season:  "-1",
			episode: "1",
			ext:     ".mkv",
			want:    "",
			wantOK:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, ok := FormatSeriesTargetName(tc.title, tc.season, tc.episode, tc.ext)
			require.Equal(t, tc.wantOK, ok)
			require.Equal(t, tc.want, got)
		})
	}
}
