package postactions

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"zamazka/internal/domain"
)

func TestSavePoster_FolderPlacementAndFallback(t *testing.T) {
	ctx := context.Background()
	savePath := filepath.Join(t.TempDir(), "downloads")

	t.Run("folder torrent saves poster.jpg and adds Root scope", func(t *testing.T) {
		key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-p1"}
		rec := makeKinoRecord("k-p1", "h-p1", savePath, "Matrix/Matrix.mkv", "Matrix/Matrix (1999).mkv")
		repo := newFakeRepo()
		repo.seed(rec)
		torrents := newFakeTorrents()
		torrents.views["h-p1"] = domain.PostActionTorrentView{
			Hash: "h-p1", Present: true, SavePath: savePath,
			ContentPath: filepath.Join(savePath, "Matrix"),
			Files:       []domain.InputSnapshotFile{{Path: "Matrix/Matrix (1999).mkv"}},
		}
		fetcher := &fakePosterFetcher{poster: &domain.DownloadedPoster{Content: []byte("jpg"), Extension: ".jpg", ContentType: "image/jpeg"}}
		svc := makeTestService(repo, torrents, fetcher, newFakeFiles(), newFakeGuard())

		out, err := svc.SavePoster(ctx, &domain.PostActionPosterRequest{Key: key, Revision: "rev-1", PosterURL: "https://example.com/p.jpg"})
		if err != nil {
			t.Fatalf("SavePoster failed: %v", err)
		}
		wantPath := filepath.Join(savePath, "Matrix", "poster.jpg")
		if out.FilePath != wantPath {
			t.Fatalf("got %q, want %q", out.FilePath, wantPath)
		}
		updated, _ := repo.GetCompletedForPostActions(ctx, key)
		if len(updated.Completed.Fact.Scopes) != 1 || updated.Completed.Fact.Scopes[0].Root != savePath {
			t.Fatalf("expected Root scope added, got %+v", updated.Completed.Fact.Scopes)
		}
	})

	t.Run("folder torrent falls back to folder.jpg and rejects double collision", func(t *testing.T) {
		key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-p2"}
		rec := makeKinoRecord("k-p2", "h-p2", savePath, "Matrix/Matrix.mkv", "Matrix/Matrix (1999).mkv")
		repo := newFakeRepo()
		repo.seed(rec)
		torrents := newFakeTorrents()
		torrents.views["h-p2"] = domain.PostActionTorrentView{
			Hash: "h-p2", Present: true, SavePath: savePath,
			ContentPath: filepath.Join(savePath, "Matrix"),
			Files: []domain.InputSnapshotFile{
				{Path: "Matrix/Matrix (1999).mkv"},
				{Path: "Matrix/poster.jpg"},
			},
		}
		fetcher := &fakePosterFetcher{poster: &domain.DownloadedPoster{Content: []byte("jpg"), Extension: ".jpg"}}
		svc := makeTestService(repo, torrents, fetcher, newFakeFiles(), newFakeGuard())

		out, err := svc.SavePoster(ctx, &domain.PostActionPosterRequest{Key: key, Revision: "rev-1", PosterURL: "https://example.com/p.jpg"})
		if err != nil || out.FileName != "folder.jpg" {
			t.Fatalf("expected folder.jpg fallback, got %+v / %v", out, err)
		}

		// Fresh record where both poster.jpg and folder.jpg belong to the torrent itself.
		key2 := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-p2b"}
		rec2 := makeKinoRecord("k-p2b", "h-p2b", savePath, "Matrix/Matrix.mkv", "Matrix/Matrix (1999).mkv")
		repo.seed(rec2)
		torrents.views["h-p2b"] = domain.PostActionTorrentView{
			Hash: "h-p2b", Present: true, SavePath: savePath,
			ContentPath: filepath.Join(savePath, "Matrix"),
			Files: []domain.InputSnapshotFile{
				{Path: "Matrix/Matrix (1999).mkv"},
				{Path: "Matrix/poster.jpg"},
				{Path: "Matrix/folder.jpg"},
			},
		}
		_, err = svc.SavePoster(ctx, &domain.PostActionPosterRequest{Key: key2, Revision: "rev-1", PosterURL: "https://example.com/p2.jpg"})
		if !errors.Is(err, domain.ErrPostActionTargetConflict) {
			t.Fatalf("expected ErrPostActionTargetConflict, got %v", err)
		}
	})
}

func TestSavePoster_SingleFileAndReplaceExtension(t *testing.T) {
	ctx := context.Background()
	savePath := filepath.Join(t.TempDir(), "downloads")
	key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-p3"}
	rec := makeKinoRecord("k-p3", "h-p3", savePath, "Matrix.mkv", "Matrix (1999).mkv")
	repo := newFakeRepo()
	repo.seed(rec)
	torrents := newFakeTorrents()
	torrents.views["h-p3"] = domain.PostActionTorrentView{
		Hash: "h-p3", Present: true, SavePath: savePath,
		ContentPath: filepath.Join(savePath, "Matrix (1999).mkv"),
		Files:       []domain.InputSnapshotFile{{Path: "Matrix (1999).mkv"}},
	}
	fetcher := &fakePosterFetcher{poster: &domain.DownloadedPoster{Content: []byte("jpg"), Extension: ".jpg"}}
	files := newFakeFiles()
	svc := makeTestService(repo, torrents, fetcher, files, newFakeGuard())

	out1, err := svc.SavePoster(ctx, &domain.PostActionPosterRequest{Key: key, Revision: "rev-1", PosterURL: "https://example.com/p.jpg"})
	if err != nil || out1.FileName != "Matrix (1999)-poster.jpg" {
		t.Fatalf("unexpected first SavePoster: %+v / %v", out1, err)
	}

	fetcher.poster = &domain.DownloadedPoster{Content: []byte("png"), Extension: ".png"}
	out2, err := svc.SavePoster(ctx, &domain.PostActionPosterRequest{Key: key, Revision: out1.NewRevision, PosterURL: "https://example.com/p.png"})
	if err != nil || out2.FileName != "Matrix (1999)-poster.png" || out2.ReplacedPath != out1.FilePath {
		t.Fatalf("unexpected replace outcome: %+v / %v", out2, err)
	}
	if _, ok := files.existing[out1.FilePath]; ok {
		t.Fatal("expected old jpg poster removed")
	}
}

func TestSavePoster_ErrorAndSafetyCases(t *testing.T) {
	ctx := context.Background()
	savePath := filepath.Join(t.TempDir(), "downloads")

	t.Run("fetch failure preserves old poster and db", func(t *testing.T) {
		key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-p4"}
		oldPath := filepath.Join(savePath, "Matrix (1999)-poster.jpg")
		rec := makeKinoRecord("k-p4", "h-p4", savePath, "Matrix.mkv", "Matrix (1999).mkv")
		rec.Completed.Artifacts = []domain.ExternalArtifact{
			{ContentType: domain.CategoryKino, TorrentHash: "h-p4", Kind: domain.ArtifactPosterFile, FilePath: oldPath},
		}
		repo := newFakeRepo()
		repo.seed(rec)
		torrents := newFakeTorrents()
		torrents.views["h-p4"] = domain.PostActionTorrentView{
			Hash: "h-p4", Present: true, SavePath: savePath,
			ContentPath: filepath.Join(savePath, "Matrix (1999).mkv"),
			Files:       []domain.InputSnapshotFile{{Path: "Matrix (1999).mkv"}},
		}
		files := newFakeFiles()
		files.existing[oldPath] = []byte("old-jpg")
		fetcher := &fakePosterFetcher{err: domain.ErrPostActionPosterInvalidImage}
		svc := makeTestService(repo, torrents, fetcher, files, newFakeGuard())

		if _, err := svc.SavePoster(ctx, &domain.PostActionPosterRequest{Key: key, Revision: "rev-1", PosterURL: "https://example.com/bad.html"}); !errors.Is(err, domain.ErrPostActionPosterInvalidImage) {
			t.Fatalf("expected invalid image error, got %v", err)
		}
		if _, ok := files.existing[oldPath]; !ok || len(repo.updateCalls) != 0 {
			t.Fatal("old poster and DB must remain untouched on fetch failure")
		}
	})

	t.Run("foreign owner rejected", func(t *testing.T) {
		key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-p5"}
		rec := makeKinoRecord("k-p5", "h-p5", savePath, "Matrix/Matrix.mkv", "Matrix/Matrix (1999).mkv")
		repo := newFakeRepo()
		repo.seed(rec)
		repo.foreign[filepath.Join(savePath, "Matrix", "poster.jpg")] = "other-hash"
		torrents := newFakeTorrents()
		torrents.views["h-p5"] = domain.PostActionTorrentView{
			Hash: "h-p5", Present: true, SavePath: savePath,
			ContentPath: filepath.Join(savePath, "Matrix"),
			Files:       []domain.InputSnapshotFile{{Path: "Matrix/Matrix (1999).mkv"}},
		}
		fetcher := &fakePosterFetcher{poster: &domain.DownloadedPoster{Content: []byte("jpg"), Extension: ".jpg"}}
		svc := makeTestService(repo, torrents, fetcher, newFakeFiles(), newFakeGuard())

		if _, err := svc.SavePoster(ctx, &domain.PostActionPosterRequest{Key: key, Revision: "rev-1", PosterURL: "https://example.com/p.jpg"}); !errors.Is(err, domain.ErrPostActionTargetConflict) {
			t.Fatalf("expected ErrPostActionTargetConflict, got %v", err)
		}
	})

	t.Run("db commit failure rolls back newly created poster", func(t *testing.T) {
		key := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "k-p6"}
		rec := makeKinoRecord("k-p6", "h-p6", savePath, "Matrix/Matrix.mkv", "Matrix/Matrix (1999).mkv")
		repo := newFakeRepo()
		repo.seed(rec)
		repo.updateErr = errors.New("db down")
		torrents := newFakeTorrents()
		torrents.views["h-p6"] = domain.PostActionTorrentView{
			Hash: "h-p6", Present: true, SavePath: savePath,
			ContentPath: filepath.Join(savePath, "Matrix"),
			Files:       []domain.InputSnapshotFile{{Path: "Matrix/Matrix (1999).mkv"}},
		}
		files := newFakeFiles()
		fetcher := &fakePosterFetcher{poster: &domain.DownloadedPoster{Content: []byte("jpg"), Extension: ".jpg"}}
		svc := makeTestService(repo, torrents, fetcher, files, newFakeGuard())

		if _, err := svc.SavePoster(ctx, &domain.PostActionPosterRequest{Key: key, Revision: "rev-1", PosterURL: "https://example.com/p.jpg"}); !errors.Is(err, domain.ErrPostActionHistorySaveFailed) {
			t.Fatalf("expected ErrPostActionHistorySaveFailed, got %v", err)
		}
		if _, ok := files.existing[filepath.Join(savePath, "Matrix", "poster.jpg")]; ok {
			t.Fatal("expected newly created poster removed after DB commit failure")
		}
	})
}
