package domain

import (
	"path/filepath"
	"testing"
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
		renamedTitle.Title = "Sousou no Frieren"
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
