package postactions

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"zamazka/internal/domain"
)

func TestInspectCardState_TorrentAvailability(t *testing.T) {
	ctx := context.Background()
	savePath := filepath.Join(t.TempDir(), "movies")
	key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-1"}
	rec := makeKinoRecord("k-1", "hash-1", savePath, "The.Matrix.1999.1080p.mkv", "Matrix (1999).mkv")

	t.Run("available single file torrent", func(t *testing.T) {
		repo := newFakeRepo()
		repo.seed(rec)
		torrents := newFakeTorrents()
		torrents.views["hash-1"] = domain.PostActionTorrentView{
			Hash:        "hash-1",
			Present:     true,
			SavePath:    savePath,
			ContentPath: filepath.Join(savePath, "Matrix (1999).mkv"),
			Files:       []domain.InputSnapshotFile{{Path: "Matrix (1999).mkv", Size: 100}},
		}
		svc := makeTestService(repo, torrents, nil, newFakeFiles(), newFakeGuard())

		state, err := svc.InspectCardState(ctx, key)
		if err != nil {
			t.Fatalf("InspectCardState failed: %v", err)
		}
		if !state.Available || state.BlockedCode != domain.PostActionBlockedNone {
			t.Fatalf("expected available, got %+v", state)
		}
		if !state.IsSingleFileTorrent {
			t.Fatalf("expected IsSingleFileTorrent=true")
		}
		if state.NFOEligible {
			t.Fatalf("expected kino NFOEligible=false")
		}
	})

	t.Run("qbittorrent unavailable", func(t *testing.T) {
		repo := newFakeRepo()
		repo.seed(rec)
		torrents := newFakeTorrents()
		torrents.inspectErr = domain.ErrPostActionQBUnavailable
		svc := makeTestService(repo, torrents, nil, newFakeFiles(), newFakeGuard())

		state, err := svc.InspectCardState(ctx, key)
		if err != nil {
			t.Fatalf("expected card state without error, got %v", err)
		}
		if state.Available || state.BlockedCode != domain.PostActionBlockedQBUnavailable {
			t.Fatalf("expected qb_unavailable, got %+v", state)
		}
	})

	t.Run("torrent absent", func(t *testing.T) {
		repo := newFakeRepo()
		repo.seed(rec)
		svc := makeTestService(repo, newFakeTorrents(), nil, newFakeFiles(), newFakeGuard())

		state, err := svc.InspectCardState(ctx, key)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if state.Available || state.BlockedCode != domain.PostActionBlockedTorrentAbsent {
			t.Fatalf("expected torrent_absent, got %+v", state)
		}
	})

	t.Run("files diverged", func(t *testing.T) {
		repo := newFakeRepo()
		repo.seed(rec)
		torrents := newFakeTorrents()
		torrents.views["hash-1"] = domain.PostActionTorrentView{
			Hash:     "hash-1",
			Present:  true,
			SavePath: savePath,
			Files:    []domain.InputSnapshotFile{{Path: "Other.mkv", Size: 100}},
		}
		svc := makeTestService(repo, torrents, nil, newFakeFiles(), newFakeGuard())

		state, err := svc.InspectCardState(ctx, key)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if state.Available || state.BlockedCode != domain.PostActionBlockedFilesDiverged {
			t.Fatalf("expected files_diverged, got %+v", state)
		}
	})
}

func TestInspectCardState_RemuxDoesNotTouchQBittorrent(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	mediaRoot := filepath.Join(tmp, "media")
	targetDir := filepath.Join(mediaRoot, "Frieren", "Season 01")
	epPath := filepath.Join(targetDir, "Frieren - S01E01.mkv")

	key := domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-remux"}
	rec := &domain.PostActionRecord{
		Completed: domain.CompletedEnrichment{
			Summary: domain.HistorySummary{
				Key:         key,
				TorrentHash: "hash-r",
				Revision:    "rev-1",
				HistorySummaryData: domain.HistorySummaryData{
					Title:        "Frieren",
					Subtitle:     "S01",
					Strategy:     domain.StrategyRemux,
					BasePath:     targetDir,
					EpisodeCount: 1,
				},
			},
			Fact: domain.EnrichmentFact{
				ReportVersion: domain.HistoryReportVersion,
				Revision:      "rev-1",
				TargetPath:    targetDir,
				Scopes:        []domain.HistoryScope{{Root: mediaRoot, MediaRoot: mediaRoot, PrivateDirs: []string{targetDir}}},
			},
			Artifacts: []domain.ExternalArtifact{
				{ContentType: domain.CategoryAnime, TorrentHash: "hash-r", Kind: domain.ArtifactRemuxEpisode, FilePath: epPath, SourcePath: "raw/ep01.mkv"},
			},
		},
		Title:      "Frieren",
		Season:     1,
		Strategy:   domain.StrategyRemux,
		TargetPath: targetDir,
	}

	repo := newFakeRepo()
	repo.seed(rec)
	torrents := newFakeTorrents()
	torrents.inspectErr = errors.New("qb must not be called")
	files := newFakeFiles()
	files.existing[epPath] = []byte("mkv")

	svc := makeTestService(repo, torrents, nil, files, newFakeGuard())

	state, err := svc.InspectCardState(ctx, key)
	if err != nil {
		t.Fatalf("InspectCardState failed: %v", err)
	}
	if !state.Available || !state.IsRemux || !state.NFOEligible {
		t.Fatalf("expected available remux single-ep NFO eligible, got %+v", state)
	}
	if torrents.inspectCalls != 0 {
		t.Fatalf("expected 0 qbittorrent calls for remux, got %d", torrents.inspectCalls)
	}

	// Missing MKV blocks remux post-actions.
	delete(files.existing, epPath)
	state, err = svc.InspectCardState(ctx, key)
	if err != nil {
		t.Fatalf("InspectCardState failed: %v", err)
	}
	if state.Available || state.BlockedCode != domain.PostActionBlockedRemuxMissing {
		t.Fatalf("expected remux_missing, got %+v", state)
	}
	if torrents.inspectCalls != 0 {
		t.Fatalf("expected 0 qbittorrent calls even when missing, got %d", torrents.inspectCalls)
	}
}

func TestNewService_Validation(t *testing.T) {
	if _, err := NewService(nil); err == nil {
		t.Fatal("expected error for nil deps")
	}
	if _, err := NewService(&Dependencies{Files: newFakeFiles()}); err == nil {
		t.Fatal("expected error for missing repo")
	}
	if _, err := NewService(&Dependencies{Repo: newFakeRepo()}); err == nil {
		t.Fatal("expected error for missing files")
	}
}
