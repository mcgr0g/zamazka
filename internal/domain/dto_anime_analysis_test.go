package domain_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestAnimeAnalysisConstants(t *testing.T) {
	require.Equal(t, domain.AnimeAnalysisState("success"), domain.AnimeAnalysisStateSuccess)
	require.Equal(t, domain.AnimeAnalysisState("conflicts"), domain.AnimeAnalysisStateConflicts)
	require.Equal(t, domain.AnimeAnalysisState("unrecognized"), domain.AnimeAnalysisStateUnrecognized)

	require.Equal(t, domain.AnimeVideoRole("main"), domain.AnimeVideoRoleMain)
	require.Equal(t, domain.AnimeVideoRole("extra"), domain.AnimeVideoRoleExtra)
	require.Equal(t, domain.AnimeVideoRole("skip"), domain.AnimeVideoRoleSkip)

	require.Equal(t, domain.AnimeFileRole("main"), domain.AnimeFileRoleMain)
	require.Equal(t, domain.AnimeFileRole("extra"), domain.AnimeFileRoleExtra)
	require.Equal(t, domain.AnimeFileRole("audio"), domain.AnimeFileRoleAudio)
	require.Equal(t, domain.AnimeFileRole("subtitles"), domain.AnimeFileRoleSubtitles)
	require.Equal(t, domain.AnimeFileRole("poster"), domain.AnimeFileRolePoster)
	require.Equal(t, domain.AnimeFileRole("font"), domain.AnimeFileRoleFont)
	require.Equal(t, domain.AnimeFileRole("ignored_non_media"), domain.AnimeFileRoleIgnoredNonMedia)
	require.Equal(t, domain.AnimeFileRole("unrecognized"), domain.AnimeFileRoleUnrecognized)
	require.Equal(t, domain.AnimeFileRole("unmatched_track"), domain.AnimeFileRoleUnmatchedTrack)
	require.Equal(t, domain.AnimeFileRole("skip"), domain.AnimeFileRoleSkip)

	require.Equal(t, domain.AnimeTrackKind("audio"), domain.AnimeTrackKindAudio)
	require.Equal(t, domain.AnimeTrackKind("subtitles"), domain.AnimeTrackKindSubtitles)

	require.Equal(t, domain.AnimeEpisodeRemuxStatus("needs_build"), domain.AnimeEpisodeRemuxStatusNeedsBuild)
	require.Equal(t, domain.AnimeEpisodeRemuxStatus("reuse_ready"), domain.AnimeEpisodeRemuxStatusReuseReady)
	require.Equal(t, domain.AnimeEpisodeRemuxStatus("needs_rebuild"), domain.AnimeEpisodeRemuxStatusNeedsRebuild)

	require.Equal(t, domain.RemuxFileStatus("intact"), domain.RemuxFileIntact)
	require.Equal(t, domain.RemuxFileStatus("missing"), domain.RemuxFileMissing)
	require.Equal(t, domain.RemuxFileStatus("corrupted"), domain.RemuxFileCorrupted)
}

func TestAnimeAnalysisContractsAndPlan(t *testing.T) {
	req := domain.AnimeAnalysisRequest{
		TorrentHash:     "deadbeef",
		ManualSubmitted: true,
		Pattern:         "[%g] %t - %e",
		Title:           "One Punch Man",
		Season:          "2",
		EpisodeSelections: []domain.AnimeEpisodeSelection{
			{
				EpisodeNumber: 1,
				Videos: []domain.AnimeVideoSelection{
					{Path: "OPM/01_v1.mkv", Role: domain.AnimeVideoRoleSkip},
					{Path: "OPM/01_v2.mkv", Role: domain.AnimeVideoRoleMain},
					{Path: "OPM/01_nc.mkv", Role: domain.AnimeVideoRoleExtra},
				},
			},
		},
		VoiceGroups: []domain.AnimeGroupPreference{
			{Name: "AniDUB", Enabled: true, Order: 1},
			{Name: "StudioBand", Enabled: false, Order: 2},
		},
		SubtitleGroups: []domain.AnimeGroupPreference{
			{Name: "Crunchyroll", Enabled: true, Order: 1},
		},
	}

	require.Equal(t, "deadbeef", req.TorrentHash)
	require.Len(t, req.EpisodeSelections, 1)
	require.Len(t, req.EpisodeSelections[0].Videos, 3)
	require.Equal(t, domain.AnimeVideoRoleMain, req.EpisodeSelections[0].Videos[1].Role)
	require.Len(t, req.VoiceGroups, 2)
	require.False(t, req.VoiceGroups[1].Enabled)
	require.Len(t, req.SubtitleGroups, 1)

	ep1Video := domain.AnimeFileEntry{
		Path:             "OPM/01_v2.mkv",
		Size:             1024000,
		Role:             domain.AnimeFileRoleMain,
		RoleReason:       "selected main",
		ExtractedTitle:   "One Punch Man",
		ExtractedSeason:  "02",
		ExtractedEpisode: "01",
		EpisodeNumber:    1,
		HasEpisode:       true,
	}

	plan := &domain.AnimeEnrichmentPlan{
		TorrentHash:               "deadbeef",
		Title:                     "One Punch Man",
		SeasonCode:                "S02",
		DefaultStrategy:           domain.StrategyRemux,
		MatchedPattern:            "[%g] %t - %e",
		FirstTargetName:           "One Punch Man - S02E01.mkv",
		LastTargetName:            "One Punch Man - S02E02.mkv",
		RangeSummary:              "S02E01..S02E02",
		PartialAssembly:           true,
		HasIncompleteRemuxHistory: true,
		ReusableEpisodesCount:     1,
		BuildEpisodesCount:        1,
		PosterFile:                "OPM/poster.jpg",
		ExtraFiles:                []string{"OPM/OP.mkv", "OPM/01_nc.mkv"},
		FontFiles:                 []string{"OPM/Fonts/font.ttf"},
		SelectedVoiceGroups:       []string{"AniDUB"},
		SelectedSubtitleGroups:    []string{"Crunchyroll"},
		MissingEpisodes:           []int{3},
		SkippedFiles:              []string{"OPM/01_v1.mkv"},
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber:      1,
				EpisodeCode:        "E01",
				VideoSourcePath:    "OPM/01_v2.mkv",
				BaseTargetName:     "One Punch Man - S02E01",
				RemuxTargetName:    "One Punch Man - S02E01.mkv",
				FlatVideoTarget:    "One Punch Man - S02E01.mkv",
				RemuxStatus:        domain.AnimeEpisodeRemuxStatusReuseReady,
				ReuseReady:         true,
				ExistingTargetPath: "/media/anime/One Punch Man/Season 02/One Punch Man - S02E01.mkv",
				BuildFingerprint:   "sha256:aaa",
				Tracks: []domain.AnimeEpisodeTrackPlan{
					{
						Kind:           domain.AnimeTrackKindAudio,
						Group:          "AniDUB",
						Language:       "ru",
						SourcePath:     "OPM/RUS Sound/AniDUB/01.mka",
						FlatTargetName: "One Punch Man - S02E01.ru.AniDUB.mka",
					},
					{
						Kind:           domain.AnimeTrackKindSubtitles,
						Group:          "Crunchyroll",
						Language:       "ru",
						SourcePath:     "OPM/RUS Subs/Crunchyroll/01.ass",
						FlatTargetName: "One Punch Man - S02E01.ru.Crunchyroll.ass",
					},
				},
			},
			{
				EpisodeNumber:    2,
				EpisodeCode:      "E02",
				VideoSourcePath:  "OPM/02.mkv",
				BaseTargetName:   "One Punch Man - S02E02",
				RemuxTargetName:  "One Punch Man - S02E02.mkv",
				FlatVideoTarget:  "One Punch Man - S02E02.mkv",
				RemuxStatus:      domain.AnimeEpisodeRemuxStatusNeedsRebuild,
				ReuseReady:       false,
				BuildFingerprint: "sha256:bbb",
			},
		},
	}

	res := domain.AnimeAnalysisResult{
		State:               domain.AnimeAnalysisStateConflicts,
		TorrentHash:         "deadbeef",
		TorrentName:         "One Punch Man S02",
		Category:            "ani-raw",
		TotalSize:           2048000,
		TotalFiles:          8,
		IsIncomplete:        true,
		DefaultStrategy:     domain.StrategyFlatRename,
		Title:               "One Punch Man",
		Season:              "2",
		SeasonCode:          "S02",
		MatchedStrategyName: "default-anime",
		MatchedPattern:      "[%g] %t - %e",
		EditablePattern:     "[%g] %t - %e",
		SampleFile:          "OPM/01_v2.mkv",
		PosterFile:          "OPM/poster.jpg",
		ExtraFiles: []domain.AnimeFileEntry{
			{Path: "OPM/OP.mkv", Role: domain.AnimeFileRoleExtra, RoleReason: "ncop marker"},
		},
		FontFiles: []domain.AnimeFileEntry{
			{Path: "OPM/Fonts/font.ttf", Role: domain.AnimeFileRoleFont},
		},
		VoiceGroups: []domain.AnimeGroupSummary{
			{
				Kind:                  domain.AnimeTrackKindAudio,
				Name:                  "AniDUB",
				Enabled:               true,
				Order:                 1,
				CoverageCount:         2,
				TotalEpisodes:         2,
				MissingEpisodeNumbers: nil,
				UnmatchedTrackCount:   1,
			},
		},
		SubtitleGroups: []domain.AnimeGroupSummary{
			{
				Kind:                  domain.AnimeTrackKindSubtitles,
				Name:                  "Crunchyroll",
				Enabled:               true,
				Order:                 1,
				CoverageCount:         1,
				TotalEpisodes:         2,
				MissingEpisodeNumbers: []int{2},
				UnmatchedTrackCount:   0,
			},
		},
		EpisodeGroups: []domain.AnimeEpisodeConflictGroup{
			{
				EpisodeNumber: 1,
				EpisodeCode:   "E01",
				SelectedMain:  "OPM/01_v2.mkv",
				TargetName:    "One Punch Man - S02E01.mkv",
				HasConflict:   true,
				Videos:        []domain.AnimeFileEntry{ep1Video},
				VideoRoles: map[string]domain.AnimeVideoRole{
					"OPM/01_v1.mkv": domain.AnimeVideoRoleSkip,
					"OPM/01_v2.mkv": domain.AnimeVideoRoleMain,
					"OPM/01_nc.mkv": domain.AnimeVideoRoleExtra,
				},
			},
		},
		ConflictGroups: []domain.AnimeEpisodeConflictGroup{
			{
				EpisodeNumber: 1,
				EpisodeCode:   "E01",
				HasConflict:   true,
			},
		},
		MissingEpisodes: []int{3},
		UnmatchedTracks: []domain.AnimeFileEntry{
			{
				Path:          "OPM/RUS Sound/AniDUB/04.mka",
				Role:          domain.AnimeFileRoleUnmatchedTrack,
				TrackKind:     domain.AnimeTrackKindAudio,
				GroupName:     "AniDUB",
				Language:      "ru",
				EpisodeNumber: 4,
				HasEpisode:    true,
			},
		},
		UnrecognizedMedia: []domain.AnimeFileEntry{
			{Path: "OPM/unknown.mkv", Role: domain.AnimeFileRoleUnrecognized},
		},
		IgnoredNonMediaFiles: []domain.AnimeFileEntry{
			{Path: "OPM/readme.txt", Role: domain.AnimeFileRoleIgnoredNonMedia},
		},
		AllFiles:                  []domain.AnimeFileEntry{ep1Video},
		Warnings:                  []string{"download incomplete"},
		Conflicts:                 []string{"missing episode 3"},
		HasIncompleteRemuxHistory: true,
		ReusableEpisodesCount:     1,
		BuildEpisodesCount:        1,
		Plan:                      plan,
		PlanUnavailableReason:     "",
	}

	require.NotNil(t, res.Plan)
	require.Equal(t, domain.AnimeAnalysisStateConflicts, res.State)
	require.Equal(t, domain.StrategyFlatRename, res.DefaultStrategy)
	require.Equal(t, domain.StrategyRemux, res.Plan.DefaultStrategy)
	require.Equal(t, "One Punch Man - S02E01.ru.AniDUB.mka", res.Plan.Episodes[0].Tracks[0].FlatTargetName)
	require.True(t, res.Plan.Episodes[0].ReuseReady)
	require.Equal(t, domain.AnimeEpisodeRemuxStatusNeedsRebuild, res.Plan.Episodes[1].RemuxStatus)
}

func TestAnimeRemuxCheckpointContract(t *testing.T) {
	checkpoint := domain.AnimeRemuxCheckpoint{
		TorrentHash:      "deadbeef",
		ProcessingStatus: domain.StatusFailed,
		TargetPath:       "/media/anime/Show/Season 01",
		CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
			{
				EpisodeNumber:    1,
				TargetName:       "Show - S01E01.mkv",
				TargetFilePath:   "/media/anime/Show/Season 01/Show - S01E01.mkv",
				VideoPath:        "Show/01.mkv",
				AudioPaths:       []string{"Show/Audio/01.mka"},
				SubtitlePaths:    []string{"Show/Subs/01.ass"},
				FontPaths:        []string{"Show/Fonts/a.ttf"},
				BuildFingerprint: "fp-1",
				FileSize:         5000000,
			},
		},
	}

	require.Equal(t, domain.StatusFailed, checkpoint.ProcessingStatus)
	require.Len(t, checkpoint.CompletedEpisodes, 1)
	require.Equal(t, int64(5000000), checkpoint.CompletedEpisodes[0].FileSize)
}

func TestAnimeDiagnosticSnapshotJSONSanitization(t *testing.T) {
	ts := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	snap := domain.AnimeDiagnosticSnapshot{
		SchemaVersion:         domain.DiagnosticSnapshotSchemaVersion,
		GeneratedAt:           ts,
		TorrentHash:           "hash123",
		TorrentName:           "Anime S01",
		Category:              "ani-raw",
		State:                 domain.AnimeAnalysisStateUnrecognized,
		CommonRoot:            "Anime",
		PlanUnavailableReason: "no matching strategy",
		Warnings:              []string{"warn"},
		Conflicts:             []string{"conflict"},
		MissingEpisodes:       []int{2},
		Rules: domain.AnimeSnapshotRules{
			ActivePattern: "[%g] %e.%*",
			Strategies: []domain.AnimeSnapshotStrategy{
				{
					Name:          "anime-root",
					FolderPattern: "%t S%s",
					FilePattern:   "[%g] %e.%*",
				},
			},
			Extensions: domain.AnimeSnapshotExtensions{
				Video:     []string{".mkv"},
				Audio:     []string{".mka"},
				Subtitles: []string{".ass"},
			},
			Extras: domain.AnimeSnapshotExtras{
				Directories: []string{"extra", "specials"},
				Markers:     []string{"ncop", "nced"},
			},
			Placeholders: domain.AnimeSnapshotPlaceholders(),
			PatternNotes: domain.AnimeSnapshotPatternNotes(),
		},
		VoiceGroups: []domain.AnimeSnapshotGroup{
			{
				Kind:                  domain.AnimeTrackKindAudio,
				Name:                  "AniDUB",
				Enabled:               true,
				Order:                 1,
				CoverageCount:         1,
				TotalEpisodes:         2,
				MissingEpisodeNumbers: []int{2},
			},
		},
		PosterFile: "poster.jpg",
		Fonts: &domain.SnapshotFontsSummary{
			Count:       1,
			Directories: []string{"Fonts"},
		},
		DirectorySamples: []domain.SnapshotDirectorySample{
			{
				Dir:     "RUS Sound/AniDUB",
				Role:    "audio",
				Ext:     ".mka",
				Count:   1,
				Samples: []string{"01.mka"},
			},
		},
		Files: []domain.AnimeSnapshotFile{
			{
				Path:      "RUS Sound/AniDUB/01.mka",
				Size:      2048,
				Role:      domain.AnimeFileRoleAudio,
				GroupName: "AniDUB",
			},
		},
	}

	raw, err := json.Marshal(snap)
	require.NoError(t, err)
	rawStr := string(raw)

	rulesIdx := strings.Index(rawStr, `"rules":`)
	samplesIdx := strings.Index(rawStr, `"directory_samples":`)
	filesIdx := strings.Index(rawStr, `"files":`)
	require.Greater(t, rulesIdx, 0)
	require.Greater(t, samplesIdx, rulesIdx)
	require.Greater(t, filesIdx, samplesIdx)

	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))

	require.Equal(t, float64(domain.DiagnosticSnapshotSchemaVersion), decoded["schema_version"])
	require.Equal(t, "hash123", decoded["torrent_hash"])
	require.Equal(t, "Anime S01", decoded["torrent_name"])
	require.Equal(t, "ani-raw", decoded["category"])
	require.Equal(t, "unrecognized", decoded["state"])
	require.Equal(t, "Anime", decoded["common_root"])
	require.Contains(t, decoded, "generated_at")
	require.Contains(t, decoded, "files")
	require.Contains(t, decoded, "rules")
	require.Contains(t, decoded, "voice_groups")
	require.NotContains(t, decoded, "subtitle_groups")
	require.Contains(t, decoded, "poster_file")
	require.Contains(t, decoded, "fonts")
	require.Contains(t, decoded, "directory_samples")
	require.NotContains(t, decoded, "extra_files")
	require.NotContains(t, decoded, "font_files")
	require.Contains(t, decoded, "warnings")
	require.Contains(t, decoded, "conflicts")
	require.Contains(t, decoded, "missing_episodes")
	require.Equal(t, "no matching strategy", decoded["plan_unavailable_reason"])

	rulesMap, ok := decoded["rules"].(map[string]any)
	require.True(t, ok)
	require.Contains(t, rulesMap, "extras")
	require.Contains(t, rulesMap, "placeholders")
	require.Contains(t, rulesMap, "pattern_notes")
	require.NotContains(t, rulesMap, "matched_pattern")

	for _, forbidden := range []string{"password", "username", "url", "host", "token", "secret", "credentials"} {
		require.NotContains(t, decoded, forbidden)
	}
}
