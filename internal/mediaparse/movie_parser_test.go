package mediaparse

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func testMovieParser() *MovieParser {
	return NewMovieParser(
		[]ParseStrategy{
			{
				Name:          "Jellyfin Root",
				HasRootFolder: true,
				FolderPattern: "%t (%y)",
				FilePattern:   "%t (%y)",
			},
			{
				Name:          "Release Dot",
				HasRootFolder: false,
				FilePattern:   "%t.%y.%v.%*",
			},
		},
		MediaExtensions{
			Video:     []string{".mkv", "mp4"},
			Audio:     []string{".mka", ".ac3"},
			Subtitles: []string{".srt", ".ass"},
		},
	)
}

func TestMovieParser_ClassifyMovieFiles(t *testing.T) {
	t.Parallel()

	parser := testMovieParser()
	classified := parser.ClassifyMovieFiles([]string{
		"Movie (2024)/Movie (2024).MKV",
		"Movie (2024)/Extras/Trailer.mp4",
		"Movie (2024)/Subs/ru.srt",
		"Movie (2024)/Audio/rus.ac3",
		"Movie (2024)/readme.txt",
		"Movie (2024)/poster.jpg",
		"Movie (2024)/info.nfo",
	})

	require.Equal(t, []string{
		"Movie (2024)/Movie (2024).MKV",
		"Movie (2024)/Extras/Trailer.mp4",
	}, classified.VideoFiles)
	require.Equal(t, []string{
		"Movie (2024)/Subs/ru.srt",
		"Movie (2024)/Audio/rus.ac3",
	}, classified.AuxiliaryMedia)
	require.Equal(t, []string{
		"Movie (2024)/readme.txt",
		"Movie (2024)/poster.jpg",
		"Movie (2024)/info.nfo",
	}, classified.NonMediaFiles)
}

func TestMovieParser_ParseMovieWithStrategies_PriorityAndMultiFile(t *testing.T) {
	t.Parallel()

	parser := NewMovieParser(
		[]ParseStrategy{
			{
				Name:        "FirstPriority",
				FilePattern: "%t (%y)",
			},
			{
				Name:        "SecondPriority",
				FilePattern: "%t.%y.%v.%*",
			},
		},
		MediaExtensions{Video: []string{".mkv", ".mp4"}},
	)

	t.Run("first matching strategy wins", func(t *testing.T) {
		t.Parallel()

		outcome := parser.ParseMovieWithStrategies([]string{
			"Dune (2021).mkv",
			"Dune.2021.1080p.WEB-DL.mkv",
		})

		require.Equal(t, "FirstPriority", outcome.MatchedStrategyName)
		require.Equal(t, "%t (%y)", outcome.MatchedPattern)
		require.Equal(t, []MovieVideoMatch{
			{Path: "Dune (2021).mkv", Title: "Dune", Year: "2021"},
		}, outcome.MatchedVideos)
		require.Equal(t, []string{"Dune.2021.1080p.WEB-DL.mkv"}, outcome.UnrecognizedVideos)
	})

	t.Run("falls back to second strategy when first matches nothing", func(t *testing.T) {
		t.Parallel()

		outcome := parser.ParseMovieWithStrategies([]string{
			"Blade.Runner.1982.Directors.Cut.BDRip.mkv",
			"Blade.Runner.1982.Theatrical.BDRip.mkv",
			"Extras/Trailer.mp4",
		})

		require.Equal(t, "SecondPriority", outcome.MatchedStrategyName)
		require.Equal(t, "%t.%y.%v.%*", outcome.MatchedPattern)
		require.Len(t, outcome.MatchedVideos, 2)
		require.Equal(t, "Blade Runner", outcome.MatchedVideos[0].Title)
		require.Equal(t, "1982", outcome.MatchedVideos[0].Year)
		require.Equal(t, "Directors Cut", outcome.MatchedVideos[0].Version)
		require.Equal(t, []string{"Extras/Trailer.mp4"}, outcome.UnrecognizedVideos)
	})

	t.Run("returns all videos as unrecognized when no strategy matches", func(t *testing.T) {
		t.Parallel()

		outcome := parser.ParseMovieWithStrategies([]string{"unknown_file.mkv"})
		require.Empty(t, outcome.MatchedStrategyName)
		require.Empty(t, outcome.MatchedPattern)
		require.Empty(t, outcome.MatchedVideos)
		require.Equal(t, []string{"unknown_file.mkv"}, outcome.UnrecognizedVideos)
	})

	t.Run("has_root_folder strategy rejects single-file and mismatched root folder", func(t *testing.T) {
		t.Parallel()

		rootParser := NewMovieParser(
			[]ParseStrategy{
				{
					Name:          "RootRequired",
					HasRootFolder: true,
					FolderPattern: "%t (%y)",
					FilePattern:   "%t.%y",
				},
			},
			MediaExtensions{Video: []string{".mkv"}},
		)

		// Single-file torrent must NOT match a has_root_folder=true strategy.
		outSingle := rootParser.ParseMovieWithStrategies([]string{"Matrix.1999.mkv"})
		require.Empty(t, outSingle.MatchedVideos)
		require.Equal(t, []string{"Matrix.1999.mkv"}, outSingle.UnrecognizedVideos)

		// Wrong root folder name must NOT match even when file_pattern matches.
		outWrongDir := rootParser.ParseMovieWithStrategies([]string{"RandomRelease/Matrix.1999.mkv"})
		require.Empty(t, outWrongDir.MatchedVideos)
		require.Equal(t, []string{"RandomRelease/Matrix.1999.mkv"}, outWrongDir.UnrecognizedVideos)

		// Matching root folder + file_pattern succeeds.
		outOK := rootParser.ParseMovieWithStrategies([]string{"Matrix (1999)/Matrix.1999.mkv"})
		require.Len(t, outOK.MatchedVideos, 1)
		require.Equal(t, "Matrix", outOK.MatchedVideos[0].Title)
		require.Equal(t, "1999", outOK.MatchedVideos[0].Year)
	})

	t.Run("dot version pattern without trailing dot matches base name without ext", func(t *testing.T) {
		t.Parallel()

		dotParser := NewMovieParser(
			[]ParseStrategy{{Name: "Dot", FilePattern: "%t.%y.%v"}},
			MediaExtensions{Video: []string{".mkv"}},
		)
		out := dotParser.ParseMovieWithStrategies([]string{"Matrix.1999.DirectorsCut.mkv"})
		require.Len(t, out.MatchedVideos, 1)
		require.Equal(t, "Matrix", out.MatchedVideos[0].Title)
		require.Equal(t, "1999", out.MatchedVideos[0].Year)
		require.Equal(t, "DirectorsCut", out.MatchedVideos[0].Version)
	})
}

func TestMovieParser_ParseMovieWithPattern_AndDefaults(t *testing.T) {
	t.Parallel()

	parser := testMovieParser()
	require.Equal(t, "%t (%y)", parser.DefaultMoviePattern())
	require.NotEmpty(t, SupportedMoviePlaceholders())

	emptyParser := NewMovieParser(nil, MediaExtensions{})
	require.Equal(t, "%t (%y)", emptyParser.DefaultMoviePattern())

	outcome := parser.ParseMovieWithPattern(
		[]string{"The Matrix - 1999 - Remastered.mkv", "sample.mkv"},
		"%t - %y - %v",
	)
	require.Equal(t, "%t - %y - %v", outcome.MatchedPattern)
	require.Equal(t, []MovieVideoMatch{
		{Path: "The Matrix - 1999 - Remastered.mkv", Title: "The Matrix", Year: "1999", Version: "Remastered"},
	}, outcome.MatchedVideos)
	require.Equal(t, []string{"sample.mkv"}, outcome.UnrecognizedVideos)

	failed := parser.ParseMovieWithPattern([]string{"mystery_release.mkv"}, "%t (%y)")
	require.Empty(t, failed.MatchedPattern)
	require.Empty(t, failed.MatchedVideos)
	require.Equal(t, []string{"mystery_release.mkv"}, failed.UnrecognizedVideos)
}

func TestFormatMovieTargetName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		title   string
		year    string
		version string
		ext     string
		want    string
		wantOK  bool
	}{
		{
			name:    "full jellyfin format",
			title:   "The Matrix",
			year:    "1999",
			version: "Remastered",
			ext:     ".mkv",
			want:    "The Matrix (1999) - Remastered.mkv",
			wantOK:  true,
		},
		{
			name:   "title and year only",
			title:  "Dune",
			year:   "2021",
			ext:    "mp4",
			want:   "Dune (2021).mp4",
			wantOK: true,
		},
		{
			name:    "title and version without year",
			title:   "Blade Runner",
			version: "Final Cut",
			ext:     ".mkv",
			want:    "Blade Runner - Final Cut.mkv",
			wantOK:  true,
		},
		{
			name:   "title only with path separator and forbidden char sanitization",
			title:  "Face/Off: 1997..",
			ext:    ".mkv",
			want:   "Face Off 1997.mkv",
			wantOK: true,
		},
		{
			name:   "forbidden-only title fails",
			title:  ":::",
			ext:    ".mkv",
			want:   "",
			wantOK: false,
		},
		{
			name:    "empty title fails",
			title:   "   ",
			year:    "2024",
			version: "1080p",
			ext:     ".mkv",
			want:    "",
			wantOK:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, ok := FormatMovieTargetName(tc.title, tc.year, tc.version, tc.ext)
			require.Equal(t, tc.wantOK, ok)
			require.Equal(t, tc.want, got)
		})
	}
}
