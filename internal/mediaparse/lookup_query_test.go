package mediaparse

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestFilterPrimaryVideoPaths(t *testing.T) {
	t.Parallel()

	ext := MediaExtensions{
		Video:     []string{"mkv", ".mp4", "avi"},
		Audio:     []string{".mka", "aac", "flac"},
		Subtitles: []string{".ass", "srt", "vtt"},
	}
	extras := DefaultAnimeExtrasRules()

	t.Run("excludes auxiliary, non-media, and bonus videos when extras provided", func(t *testing.T) {
		t.Parallel()

		paths := []string{
			"Show/Season 1/Show.S01E02.MKV",
			"Show/Season 1/Show.S01E01.mp4",
			"Show/RUS Sound/Show.S01E01.mka",
			"Show/RUS Subs/Show.S01E01.ass",
			"Show/Fonts/MyFont.ttf",
			"Show/Fonts/OtherFont.otf",
			"Show/poster.jpg",
			"Show/movie.nfo",
			"Show/.ignore",
			"Show/readme.txt",
			"Show/Extras/Show.SP01.mkv",
			"Show/Season 1/NCOP/opening.mkv",
			"Show/Season 1/Show.Creditless.ED.mkv",
			`Show\Special\Show.OVA.avi`,
		}

		got := FilterPrimaryVideoPaths(paths, ext, &extras)
		require.Equal(t, []string{
			"Show/Season 1/Show.S01E02.MKV",
			"Show/Season 1/Show.S01E01.mp4",
		}, got)

		// Must not share backing array with input.
		paths[0] = "mutated.mkv"
		require.Equal(t, "Show/Season 1/Show.S01E02.MKV", got[0])
	})

	t.Run("keeps bonus videos when extras is nil", func(t *testing.T) {
		t.Parallel()

		paths := []string{
			"Show/Show.S01E01.mkv",
			"Show/Extras/Show.SP01.mkv",
			"Show/Show.NCOP.mp4",
			"Show/Show.S01E01.mka",
			"Show/Show.S01E01.ass",
			"Show/poster.png",
			"Show/font.ttf",
			"Show/info.nfo",
			"Show/.ignore",
		}

		got := FilterPrimaryVideoPaths(paths, ext, nil)
		require.Equal(t, []string{
			"Show/Show.S01E01.mkv",
			"Show/Extras/Show.SP01.mkv",
			"Show/Show.NCOP.mp4",
		}, got)
	})

	t.Run("uses common root from all paths so root named Extra is not treated as bonus dir", func(t *testing.T) {
		t.Parallel()

		paths := []string{
			"Extra/Ep01.mkv",
			"Extra/Ep02.mkv",
			"Extra/poster.jpg",
			"Extra/Bonus/Ep03.mkv",
		}

		got := FilterPrimaryVideoPaths(paths, ext, &extras)
		require.Equal(t, []string{
			"Extra/Ep01.mkv",
			"Extra/Ep02.mkv",
		}, got)
	})

	t.Run("returns nil when empty or no video files remain", func(t *testing.T) {
		t.Parallel()

		require.Nil(t, FilterPrimaryVideoPaths(nil, ext, &extras))
		require.Nil(t, FilterPrimaryVideoPaths([]string{"Show/poster.jpg", "Show/sub.ass", "Show/Extras/ncop.mkv"}, ext, &extras))
		require.Nil(t, FilterPrimaryVideoPaths([]string{"Show/Ep01.mkv"}, MediaExtensions{}, nil))
	})

	t.Run("respects custom empty extras rules", func(t *testing.T) {
		t.Parallel()

		emptyExtras := AnimeExtrasRules{}
		paths := []string{"Show/Extras/Ep01.mkv", "Show/NCOP.mkv"}
		require.Equal(t, paths, FilterPrimaryVideoPaths(paths, ext, &emptyExtras))
	})
}

func TestBuildExternalLookupQuery(t *testing.T) {
	t.Parallel()

	t.Run("title preserves punctuation and collapses whitespace for long anime title", func(t *testing.T) {
		t.Parallel()

		longTitle := `  The   Long  Anime  Title:  "Wait, Is This Really a 230-Character Title?"  —  Part 2: Re:Zero & The Mysterious World of Endless Subtitles, Seasons, OVAs, Specials, Movie Editions, and Extra Long Japanese Light Novel Adaptations?!  `
		require.GreaterOrEqual(t, len(strings.TrimSpace(longTitle)), 230)

		got := BuildExternalLookupQuery(domain.ExternalLookupSourceTitleField, longTitle, "ignored.folder", []string{"ignored.mkv"})
		want := `The Long Anime Title: "Wait, Is This Really a 230-Character Title?" — Part 2: Re:Zero & The Mysterious World of Endless Subtitles, Seasons, OVAs, Specials, Movie Editions, and Extra Long Japanese Light Novel Adaptations?!`
		require.Equal(t, want, got)
		require.Equal(t, "", BuildExternalLookupQuery(domain.ExternalLookupSourceTitleField, "   \t\n  ", "folder", []string{"a.mkv"}))
	})

	t.Run("folder cleans separators, preserves punctuation, and falls back to common root", func(t *testing.T) {
		t.Parallel()

		require.Equal(t,
			"Mr Robot S01 1080p GROUP",
			BuildExternalLookupQuery(domain.ExternalLookupSourceFolder, "", "Mr.Robot_S01-1080p.GROUP", []string{"Other/ep01.mkv"}),
		)
		require.Equal(t,
			"Steins;Gate 0",
			BuildExternalLookupQuery(domain.ExternalLookupSourceFolder, "", "Steins;Gate 0", nil),
		)
		require.Equal(t,
			"Fallback Root Folder",
			BuildExternalLookupQuery(domain.ExternalLookupSourceFolder, "", "   ", []string{"Fallback.Root_Folder/Ep01.mkv", "Fallback.Root_Folder/Ep02.mkv"}),
		)
		require.Equal(t,
			"",
			BuildExternalLookupQuery(domain.ExternalLookupSourceFolder, "", "", []string{"RootA/Ep01.mkv", "RootB/Ep02.mkv"}),
		)
		require.Equal(t,
			"",
			BuildExternalLookupQuery(domain.ExternalLookupSourceFolder, "", "", nil),
		)
		require.Equal(t,
			"",
			BuildExternalLookupQuery(domain.ExternalLookupSourceFolder, "", "._-", nil),
		)
	})

	t.Run("files handles single, pair, strict intersection, majority fallback, deduplication, and casing", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name  string
			paths []string
			want  string
		}{
			{
				name:  "empty slice",
				paths: nil,
				want:  "",
			},
			{
				name:  "only separator names",
				paths: []string{"..mkv", "___---.mp4"},
				want:  "",
			},
			{
				name:  "single file strips extension and separators and deduplicates",
				paths: []string{"Show/Dune.Part_Two-2024.part.1080p.mkv"},
				want:  "Dune Part Two 2024 1080p",
			},
			{
				name: "two files keep ordered case-insensitive intersection with first-file casing",
				paths: []string{
					"Root/Frieren.Beyond.Journeys.End.01.1080p.mkv",
					"Root/frieren.beyond.journeys.end.02.720p.mkv",
				},
				want: "Frieren Beyond Journeys End",
			},
			{
				name: "two files with no common tokens return empty",
				paths: []string{
					"First.Movie.mkv",
					"Second.Film.mkv",
				},
				want: "",
			},
			{
				name: "three files with strict intersection",
				paths: []string{
					"Pack/Dungeon.Meshi.01.WEB-DL.mkv",
					"Pack/dungeon.meshi.02.WEB-DL.mkv",
					"Pack/DUNGEON.MESHI.03.web-dl.mkv",
				},
				want: "Dungeon Meshi WEB DL",
			},
			{
				name: "three files with one outlier trigger ceil(n/2) fallback",
				paths: []string{
					"Pack/Cowboy.Bebop.Ep01.mkv",
					"Pack/cowboy.bebop.Ep02.mkv",
					"Pack/Preview.Clip.mkv",
				},
				want: "Cowboy Bebop",
			},
			{
				name: "four files require at least two occurrences on fallback",
				paths: []string{
					"Pack/Spy.x.Family.01.mkv",
					"Pack/spy.x.family.02.mkv",
					"Pack/Teaser.Alpha.mkv",
					"Pack/Trailer.Beta.mkv",
				},
				want: "Spy x Family",
			},
			{
				name: "five files require at least three occurrences on fallback",
				paths: []string{
					"Pack/Vinland.Saga.01.mkv",
					"Pack/vinland.saga.02.mkv",
					"Pack/Teaser.Alpha.mkv",
					"Pack/Trailer.Beta.mkv",
					"Pack/Promo.Gamma.mkv",
				},
				want: "",
			},
			{
				name: "duplicate token in a single filename counts only once",
				paths: []string{
					"Pack/Echo.echo.ECHO.01.mkv",
					"Pack/Other.02.mkv",
					"Pack/Third.03.mkv",
				},
				want: "",
			},
			{
				name: "skips empty cleaned filenames when computing intersection count",
				paths: []string{
					"Pack/..mkv",
					"Pack/Violet.Evergarden.01.mkv",
					"Pack/violet.evergarden.02.mkv",
				},
				want: "Violet Evergarden",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got := BuildExternalLookupQuery(domain.ExternalLookupSourceFiles, "", "", tc.paths)
				require.Equal(t, tc.want, got)
			})
		}
	})

	t.Run("unknown source returns empty", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "", BuildExternalLookupQuery(domain.ExternalLookupSource("unknown"), "Title", "Folder", []string{"File.mkv"}))
	})
}
