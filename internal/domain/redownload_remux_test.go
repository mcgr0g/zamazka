package domain

import (
	"path/filepath"
	"testing"
)

const (
	testRenamedAnimeTitle = "Sousou no Frieren"
	testSeasonTwo         = "S02"
)

func makeRemuxFixture(root string, videoSize, audioSize, subSize, fontSize int64) (*AnimeEnrichmentPlan, []ExternalArtifact) {
	video := root + "/ep01.mkv"
	audio := root + "/RUS Sound/StudioBand/ep01.mka"
	sub := root + "/RUS Subs/Crunchyroll/ep01.ass"
	font := root + "/Fonts/arial.ttf"

	plan := &AnimeEnrichmentPlan{
		TorrentHash:      "h-" + root,
		Title:            "Frieren",
		SeasonCode:       "S01",
		SelectedStrategy: StrategyRemux,
		FontFiles:        []string{font},
		Episodes: []AnimeEpisodePlan{
			{
				EpisodeNumber:   1,
				EpisodeCode:     "E01",
				VideoSourcePath: video,
				BaseTargetName:  "Frieren - S01E01",
				RemuxTargetName: "Frieren - S01E01.mkv",
				Tracks: []AnimeEpisodeTrackPlan{
					{Kind: AnimeTrackKindAudio, Group: "StudioBand", Language: "ru", SourcePath: audio},
					{Kind: AnimeTrackKindSubtitles, Group: "Crunchyroll", Language: "rus", SourcePath: sub},
				},
			},
		},
		Snapshot: BuildInputSnapshot("h-"+root, []InputSnapshotFile{
			{Path: video, Size: videoSize},
			{Path: audio, Size: audioSize},
			{Path: sub, Size: subSize},
			{Path: font, Size: fontSize},
		}, "v1", "v1"),
	}

	targetPath := filepath.FromSlash("/media/ani-ready/Frieren/Season 01/Frieren - S01E01.mkv")
	artifacts := []ExternalArtifact{
		{
			ContentType: CategoryAnime,
			TorrentHash: plan.TorrentHash,
			Kind:        ArtifactRemuxEpisode,
			FilePath:    targetPath,
			Identity:    FileIdentity{Size: 999999, ModTimeUnixNano: 12345},
		},
	}
	return plan, artifacts
}

func TestEvaluateRemuxRedownloadReuse(t *testing.T) {
	baseTarget := filepath.FromSlash("/media/ani-ready")

	t.Run("nil input or nil new plan returns empty map", func(t *testing.T) {
		if got := EvaluateRemuxRedownloadReuse(nil); len(got) != 0 {
			t.Fatalf("expected empty map, got %+v", got)
		}
		if got := EvaluateRemuxRedownloadReuse(&RemuxRedownloadReuseInput{}); len(got) != 0 {
			t.Fatalf("expected empty map, got %+v", got)
		}
	})

	t.Run("nil old plan marks episodes as new_episode", func(t *testing.T) {
		newPlan, _ := makeRemuxFixture("Frieren [1-10]", 1000, 200, 50, 300)
		got := EvaluateRemuxRedownloadReuse(&RemuxRedownloadReuseInput{
			TargetCategorySavePath: baseTarget,
			NewPlan:                newPlan,
		})
		if got[1].FingerprintAndSizesOK || got[1].Reason != remuxReuseReasonNewEpisode {
			t.Fatalf("unexpected decision: %+v", got[1])
		}
	})

	t.Run("unchanged episode across root folder rename reuses ready MKV and normalizes language", func(t *testing.T) {
		oldPlan, arts := makeRemuxFixture("Frieren [1-8]", 1000, 200, 50, 300)
		newPlan, _ := makeRemuxFixture("Frieren [1-10]", 1000, 200, 50, 300)
		// Normalize "ru" -> "rus" must still match.
		newPlan.Episodes[0].Tracks[0].Language = "rus"
		// Add a second episode (new).
		newEp2 := newPlan.Episodes[0]
		newEp2.EpisodeNumber = 2
		newEp2.EpisodeCode = "E02"
		newEp2.VideoSourcePath = "Frieren [1-10]/ep02.mkv"
		newEp2.BaseTargetName = "Frieren - S01E02"
		newEp2.RemuxTargetName = "Frieren - S01E02.mkv"
		newPlan.Episodes = append(newPlan.Episodes, newEp2)

		got := EvaluateRemuxRedownloadReuse(&RemuxRedownloadReuseInput{
			TargetCategorySavePath: baseTarget,
			OldPlan:                oldPlan,
			NewPlan:                newPlan,
			OldArtifacts:           arts,
		})
		if !got[1].FingerprintAndSizesOK || got[1].ExpectedMKVSize != 999999 || got[1].Reason != remuxReuseReasonMatch {
			t.Fatalf("expected episode 1 reuse match, got %+v", got[1])
		}
		if got[2].FingerprintAndSizesOK || got[2].Reason != remuxReuseReasonNewEpisode {
			t.Fatalf("expected episode 2 new_episode, got %+v", got[2])
		}
	})
}

func TestEvaluateRemuxRedownloadReuse_Invalidates(t *testing.T) {
	baseTarget := filepath.FromSlash("/media/ani-ready")

	t.Run("source size changes force rebuild", func(t *testing.T) {
		cases := []struct {
			name   string
			v, a   int64
			s, fnt int64
		}{
			{"video size changed", 1001, 200, 50, 300},
			{"audio size changed", 1000, 201, 50, 300},
			{"subtitle size changed", 1000, 200, 51, 300},
			{"font size changed", 1000, 200, 50, 301},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				oldPlan, arts := makeRemuxFixture("Frieren [1-8]", 1000, 200, 50, 300)
				newPlan, _ := makeRemuxFixture("Frieren [1-8]", tc.v, tc.a, tc.s, tc.fnt)
				got := EvaluateRemuxRedownloadReuse(&RemuxRedownloadReuseInput{
					TargetCategorySavePath: baseTarget,
					OldPlan:                oldPlan,
					NewPlan:                newPlan,
					OldArtifacts:           arts,
				})
				if got[1].FingerprintAndSizesOK || got[1].Reason != remuxReuseReasonSourceSizeChanged {
					t.Fatalf("expected source_size_changed, got %+v", got[1])
				}
			})
		}
	})

	t.Run("composition changes force rebuild", func(t *testing.T) {
		oldPlan, arts := makeRemuxFixture("Frieren [1-8]", 1000, 200, 50, 300)

		swapped, _ := makeRemuxFixture("Frieren [1-8]", 1000, 200, 50, 300)
		swapped.Episodes[0].Tracks[0], swapped.Episodes[0].Tracks[1] = swapped.Episodes[0].Tracks[1], swapped.Episodes[0].Tracks[0]

		langChanged, _ := makeRemuxFixture("Frieren [1-8]", 1000, 200, 50, 300)
		langChanged.Episodes[0].Tracks[0].Language = "eng"

		groupChanged, _ := makeRemuxFixture("Frieren [1-8]", 1000, 200, 50, 300)
		groupChanged.Episodes[0].Tracks[0].Group = "AniLibria"

		fontAdded, _ := makeRemuxFixture("Frieren [1-8]", 1000, 200, 50, 300)
		fontAdded.FontFiles = append(fontAdded.FontFiles, "Frieren [1-8]/Fonts/bold.ttf")

		for name, np := range map[string]*AnimeEnrichmentPlan{
			"swapped":      swapped,
			"langChanged":  langChanged,
			"groupChanged": groupChanged,
			"fontAdded":    fontAdded,
		} {
			t.Run(name, func(t *testing.T) {
				got := EvaluateRemuxRedownloadReuse(&RemuxRedownloadReuseInput{
					TargetCategorySavePath: baseTarget,
					OldPlan:                oldPlan,
					NewPlan:                np,
					OldArtifacts:           arts,
				})
				if got[1].FingerprintAndSizesOK || got[1].Reason != remuxReuseReasonCompositionChanged {
					t.Fatalf("expected composition_changed, got %+v", got[1])
				}
			})
		}
	})

	t.Run("target path changed and missing or zero-size artifact block reuse", func(t *testing.T) {
		oldPlan, arts := makeRemuxFixture("Frieren [1-8]", 1000, 200, 50, 300)
		renamedTitle, _ := makeRemuxFixture("Frieren [1-8]", 1000, 200, 50, 300)
		renamedTitle.Title = testRenamedAnimeTitle
		gotTitle := EvaluateRemuxRedownloadReuse(&RemuxRedownloadReuseInput{
			TargetCategorySavePath: baseTarget,
			OldPlan:                oldPlan,
			NewPlan:                renamedTitle,
			OldArtifacts:           arts,
		})
		if gotTitle[1].FingerprintAndSizesOK || gotTitle[1].Reason != remuxReuseReasonTargetPathChanged {
			t.Fatalf("expected target_path_changed, got %+v", gotTitle[1])
		}

		newPlan, _ := makeRemuxFixture("Frieren [1-8]", 1000, 200, 50, 300)
		gotMissing := EvaluateRemuxRedownloadReuse(&RemuxRedownloadReuseInput{
			TargetCategorySavePath: baseTarget,
			OldPlan:                oldPlan,
			NewPlan:                newPlan,
			OldArtifacts:           nil,
		})
		if gotMissing[1].FingerprintAndSizesOK || gotMissing[1].Reason != remuxReuseReasonArtifactMissing {
			t.Fatalf("expected artifact_missing, got %+v", gotMissing[1])
		}

		zeroArts := []ExternalArtifact{arts[0]}
		zeroArts[0].Identity.Size = 0
		gotZero := EvaluateRemuxRedownloadReuse(&RemuxRedownloadReuseInput{
			TargetCategorySavePath: baseTarget,
			OldPlan:                oldPlan,
			NewPlan:                newPlan,
			OldArtifacts:           zeroArts,
		})
		if gotZero[1].FingerprintAndSizesOK || gotZero[1].Reason != remuxReuseReasonArtifactMissing {
			t.Fatalf("expected artifact_missing for zero size, got %+v", gotZero[1])
		}
	})
}

func TestEvaluateRemuxRedownloadReuse_AfterPostActionsRename(t *testing.T) {
	baseTarget := filepath.FromSlash("/media/ani-ready")

	t.Run("title and season rename via post-actions reuses moved MKV via SourcePath", func(t *testing.T) {
		oldPlan, _ := makeRemuxFixture("Frieren [1-8]", 1000, 200, 50, 300)
		movedTarget := filepath.FromSlash("/media/ani-ready/Sousou no Frieren/Season 02/Sousou no Frieren - S02E01.mkv")
		arts := []ExternalArtifact{{
			ContentType: CategoryAnime,
			TorrentHash: oldPlan.TorrentHash,
			Kind:        ArtifactRemuxEpisode,
			FilePath:    movedTarget,
			SourcePath:  "Frieren [1-8]/ep01.mkv",
			Identity:    FileIdentity{Size: 999999, ModTimeUnixNano: 12345},
		}}

		newPlan, _ := makeRemuxFixture("Frieren [1-10]", 1000, 200, 50, 300)
		newPlan.Title = testRenamedAnimeTitle
		newPlan.SeasonCode = testSeasonTwo
		newPlan.Episodes[0].BaseTargetName = "Sousou no Frieren - S02E01"
		newPlan.Episodes[0].RemuxTargetName = "Sousou no Frieren - S02E01.mkv"

		got := EvaluateRemuxRedownloadReuse(&RemuxRedownloadReuseInput{
			TargetCategorySavePath: baseTarget,
			OldPlan:                oldPlan,
			NewPlan:                newPlan,
			OldArtifacts:           arts,
		})
		if !got[1].FingerprintAndSizesOK || got[1].ExpectedMKVSize != 999999 || got[1].Reason != remuxReuseReasonMatch {
			t.Fatalf("expected moved MKV reused after post-actions rename, got %+v", got[1])
		}
	})

	t.Run("custom pattern episode renumbering via post-actions reuses MKV via SourcePath", func(t *testing.T) {
		oldPlan, _ := makeRemuxFixture("Frieren [1-8]", 1000, 200, 50, 300)
		movedTarget := filepath.FromSlash("/media/ani-ready/Sousou no Frieren/Season 02/Sousou no Frieren - S02E13.mkv")
		arts := []ExternalArtifact{{
			ContentType: CategoryAnime,
			TorrentHash: oldPlan.TorrentHash,
			Kind:        ArtifactRemuxEpisode,
			FilePath:    movedTarget,
			SourcePath:  "Frieren [1-8]/ep01.mkv",
			Identity:    FileIdentity{Size: 999999, ModTimeUnixNano: 12345},
		}}

		newPlan, _ := makeRemuxFixture("Frieren [1-10]", 1000, 200, 50, 300)
		newPlan.Title = testRenamedAnimeTitle
		newPlan.SeasonCode = testSeasonTwo
		newPlan.Episodes[0].EpisodeNumber = 13
		newPlan.Episodes[0].EpisodeCode = "E13"
		newPlan.Episodes[0].BaseTargetName = "Sousou no Frieren - S02E13"
		newPlan.Episodes[0].RemuxTargetName = "Sousou no Frieren - S02E13.mkv"

		got := EvaluateRemuxRedownloadReuse(&RemuxRedownloadReuseInput{
			TargetCategorySavePath: baseTarget,
			OldPlan:                oldPlan,
			NewPlan:                newPlan,
			OldArtifacts:           arts,
		})
		if !got[13].FingerprintAndSizesOK || got[13].ExpectedMKVSize != 999999 || got[13].Reason != remuxReuseReasonMatch {
			t.Fatalf("expected renumbered MKV reused as episode 13, got %+v", got[13])
		}
	})

	t.Run("safety invalidations after post-actions rename", func(t *testing.T) {
		oldPlan, _ := makeRemuxFixture("Frieren [1-8]", 1000, 200, 50, 300)
		movedTarget := filepath.FromSlash("/media/ani-ready/Sousou no Frieren/Season 02/Sousou no Frieren - S02E01.mkv")
		arts := []ExternalArtifact{{
			ContentType: CategoryAnime,
			TorrentHash: oldPlan.TorrentHash,
			Kind:        ArtifactRemuxEpisode,
			FilePath:    movedTarget,
			SourcePath:  "Frieren [1-8]/ep01.mkv",
			Identity:    FileIdentity{Size: 999999, ModTimeUnixNano: 12345},
		}}
		makeRenamedNew := func(videoSize int64) *AnimeEnrichmentPlan {
			np, _ := makeRemuxFixture("Frieren [1-10]", videoSize, 200, 50, 300)
			np.Title = testRenamedAnimeTitle
			np.SeasonCode = testSeasonTwo
			np.Episodes[0].BaseTargetName = "Sousou no Frieren - S02E01"
			np.Episodes[0].RemuxTargetName = "Sousou no Frieren - S02E01.mkv"
			return np
		}

		gotSize := EvaluateRemuxRedownloadReuse(&RemuxRedownloadReuseInput{
			TargetCategorySavePath: baseTarget,
			OldPlan:                oldPlan,
			NewPlan:                makeRenamedNew(1001),
			OldArtifacts:           arts,
		})
		if gotSize[1].FingerprintAndSizesOK || gotSize[1].Reason != remuxReuseReasonSourceSizeChanged {
			t.Fatalf("expected source_size_changed, got %+v", gotSize[1])
		}

		trackChanged := makeRenamedNew(1000)
		trackChanged.Episodes[0].Tracks[0].Group = "AniLibria"
		gotTrack := EvaluateRemuxRedownloadReuse(&RemuxRedownloadReuseInput{
			TargetCategorySavePath: baseTarget,
			OldPlan:                oldPlan,
			NewPlan:                trackChanged,
			OldArtifacts:           arts,
		})
		if gotTrack[1].FingerprintAndSizesOK || gotTrack[1].Reason != remuxReuseReasonCompositionChanged {
			t.Fatalf("expected composition_changed for track change, got %+v", gotTrack[1])
		}

		foreignSrcArts := []ExternalArtifact{arts[0]}
		foreignSrcArts[0].SourcePath = "Frieren [1-8]/other.mkv"
		gotForeignSrc := EvaluateRemuxRedownloadReuse(&RemuxRedownloadReuseInput{
			TargetCategorySavePath: baseTarget,
			OldPlan:                oldPlan,
			NewPlan:                makeRenamedNew(1000),
			OldArtifacts:           foreignSrcArts,
		})
		if gotForeignSrc[1].FingerprintAndSizesOK || gotForeignSrc[1].Reason != remuxReuseReasonCompositionChanged {
			t.Fatalf("expected composition_changed for unknown SourcePath, got %+v", gotForeignSrc[1])
		}

		noSrcArts := []ExternalArtifact{arts[0]}
		noSrcArts[0].SourcePath = ""
		gotNoSrc := EvaluateRemuxRedownloadReuse(&RemuxRedownloadReuseInput{
			TargetCategorySavePath: baseTarget,
			OldPlan:                oldPlan,
			NewPlan:                makeRenamedNew(1000),
			OldArtifacts:           noSrcArts,
		})
		if gotNoSrc[1].FingerprintAndSizesOK || gotNoSrc[1].Reason != remuxReuseReasonTargetPathChanged {
			t.Fatalf("expected target_path_changed fallback without SourcePath, got %+v", gotNoSrc[1])
		}
	})
}
