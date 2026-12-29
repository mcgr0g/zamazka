package db

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func openTestRepository(t *testing.T) *Repository {
	t.Helper()
	store, err := New(t.TempDir(), slog.Default())
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close test store: %v", err)
		}
	})
	return NewRepository(store, slog.Default())
}

func TestRepositoryAnimeProcessingErrorRoundTrip(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	anime := &domain.Anime{
		ID:               "anime-1",
		TorrentHash:      "hash-anime-1",
		Title:            "Frieren",
		Season:           1,
		DetectedBase:     "Frieren - ",
		DetectedParts:    []string{"01", "02"},
		Strategy:         string(domain.StrategyRemux),
		Mode:             "auto",
		ProcessingStatus: string(domain.StatusFailed),
		ProcessingError:  "mkvmerge exited with code 2",
		Applied:          false,
		Orphaned:         false,
		SavePath:         "/downloads/anime/frieren",
		TargetPath:       "/media/anime/frieren",
	}

	if err := repo.SaveAnime(ctx, anime); err != nil {
		t.Fatalf("SaveAnime: %v", err)
	}

	gotByHash, err := repo.GetAnimeByHash(ctx, anime.TorrentHash)
	if err != nil {
		t.Fatalf("GetAnimeByHash: %v", err)
	}
	if gotByHash.ProcessingError != anime.ProcessingError {
		t.Fatalf("GetAnimeByHash ProcessingError = %q, want %q", gotByHash.ProcessingError, anime.ProcessingError)
	}

	anime.ProcessingStatus = string(domain.StatusCompleted)
	anime.ProcessingError = ""
	anime.Applied = true
	if saveErr := repo.SaveAnime(ctx, anime); saveErr != nil {
		t.Fatalf("SaveAnime update: %v", saveErr)
	}

	updated, err := repo.GetAnimeByHash(ctx, anime.TorrentHash)
	if err != nil {
		t.Fatalf("GetAnimeByHash after update: %v", err)
	}
	if updated.ProcessingStatus != string(domain.StatusCompleted) || updated.ProcessingError != "" || !updated.Applied {
		t.Fatalf("updated anime = %+v, want completed with empty error and applied=true", updated)
	}
}

func TestRepositoryListAnimeStatesByHashes(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	emptyStates, err := repo.ListAnimeStatesByHashes(ctx, nil)
	if err != nil {
		t.Fatalf("ListAnimeStatesByHashes(nil): %v", err)
	}
	if len(emptyStates) != 0 {
		t.Fatalf("expected empty map for nil hashes, got %+v", emptyStates)
	}

	fixtures := []*domain.Anime{
		{
			ID:               "a-proc",
			TorrentHash:      "h-proc",
			Title:            "Processing Show",
			Season:           1,
			DetectedParts:    []string{"01"},
			Strategy:         string(domain.StrategyRemux),
			Mode:             "auto",
			ProcessingStatus: string(domain.StatusProcessing),
			SavePath:         "/dl/a1",
		},
		{
			ID:               "a-fail",
			TorrentHash:      "h-fail",
			Title:            "Failed Show",
			Season:           1,
			DetectedParts:    []string{"01"},
			Strategy:         string(domain.StrategyRemux),
			Mode:             "auto",
			ProcessingStatus: string(domain.StatusFailed),
			ProcessingError:  "no space left on device",
			SavePath:         "/dl/a2",
		},
		{
			ID:               "a-done",
			TorrentHash:      "h-done",
			Title:            "Done Show",
			Season:           1,
			DetectedParts:    []string{"01"},
			Strategy:         string(domain.StrategyRemux),
			Mode:             "auto",
			ProcessingStatus: string(domain.StatusCompleted),
			Applied:          true,
			SavePath:         "/dl/a3",
		},
	}
	for _, a := range fixtures {
		if saveErr := repo.SaveAnime(ctx, a); saveErr != nil {
			t.Fatalf("SaveAnime(%s): %v", a.TorrentHash, saveErr)
		}
	}

	states, err := repo.ListAnimeStatesByHashes(ctx, []string{"h-proc", "h-fail", "h-done", "h-missing"})
	if err != nil {
		t.Fatalf("ListAnimeStatesByHashes: %v", err)
	}
	assertAnimeStatesMap(t, states)
}

func assertAnimeStatesMap(t *testing.T, states map[string]domain.AnimeHistoryState) {
	t.Helper()
	if len(states) != 3 {
		t.Fatalf("expected 3 states, got %d: %+v", len(states), states)
	}

	if st := states["h-proc"]; st.ProcessingStatus != domain.StatusProcessing || st.ProcessingError != "" || st.Applied {
		t.Fatalf("unexpected h-proc state: %+v", st)
	}
	if st := states["h-fail"]; st.ProcessingStatus != domain.StatusFailed || st.ProcessingError != "no space left on device" || st.Applied {
		t.Fatalf("unexpected h-fail state: %+v", st)
	}
	if st := states["h-done"]; st.ProcessingStatus != domain.StatusCompleted || !st.Applied {
		t.Fatalf("unexpected h-done state: %+v", st)
	}
	if _, exists := states["h-missing"]; exists {
		t.Fatalf("h-missing should not be present in result")
	}
}

func TestRepositoryListAnimeStatesByHashesRemuxProgress(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	plan3 := `{"Episodes":[{"EpisodeNumber":1},{"EpisodeNumber":2},{"EpisodeNumber":3}]}`
	fixtures := []*domain.Anime{
		{
			ID:               "a-prog",
			TorrentHash:      "h-prog",
			Title:            "In Progress",
			Strategy:         string(domain.StrategyRemux),
			Mode:             "auto",
			ProcessingStatus: string(domain.StatusProcessing),
			SavePath:         "/dl/prog",
			PlanJSON:         plan3,
		},
		{
			ID:               "a-clamp",
			TorrentHash:      "h-clamp",
			Title:            "Clamped Progress",
			Strategy:         string(domain.StrategyRemux),
			Mode:             "auto",
			ProcessingStatus: string(domain.StatusProcessing),
			SavePath:         "/dl/clamp",
			PlanJSON:         `{"Episodes":[{"EpisodeNumber":1}]}`,
		},
		{
			ID:               "a-staged",
			TorrentHash:      "h-staged",
			Title:            "Staged Progress",
			Strategy:         string(domain.StrategyRemux),
			Mode:             "auto",
			ProcessingStatus: string(domain.StatusProcessing),
			SavePath:         "/dl/staged",
			PlanJSON:         plan3,
		},
		{
			ID:               "a-bad",
			TorrentHash:      "h-bad",
			Title:            "Bad Plan JSON",
			Strategy:         string(domain.StrategyRemux),
			Mode:             "auto",
			ProcessingStatus: string(domain.StatusProcessing),
			SavePath:         "/dl/bad",
			PlanJSON:         `{not-valid-json`,
		},
		{
			ID:               "a-empty",
			TorrentHash:      "h-empty",
			Title:            "Empty Plan JSON",
			Strategy:         string(domain.StrategyRemux),
			Mode:             "auto",
			ProcessingStatus: string(domain.StatusProcessing),
			SavePath:         "/dl/empty",
		},
	}
	for _, a := range fixtures {
		if err := repo.SaveAnime(ctx, a); err != nil {
			t.Fatalf("SaveAnime(%s): %v", a.TorrentHash, err)
		}
	}

	for _, rec := range []struct {
		hash string
		ep   int
	}{
		{"h-prog", 1}, {"h-prog", 2},
		{"h-clamp", 1}, {"h-clamp", 2},
	} {
		if err := repo.UpsertRemuxEpisode(ctx, rec.hash, domain.AnimeCompletedEpisodeRecord{
			EpisodeNumber:    rec.ep,
			TargetName:       "ep",
			TargetFilePath:   "/media/ep.mkv",
			VideoPath:        "ep.mkv",
			BuildFingerprint: "fp",
		}); err != nil {
			t.Fatalf("UpsertRemuxEpisode(%s, %d): %v", rec.hash, rec.ep, err)
		}
	}
	if _, err := repo.store.ExecContext(ctx, `UPDATE anime SET remux_finalization_json = '{"id":"stage-1"}' WHERE torrent_hash = ?`, "h-staged"); err != nil {
		t.Fatalf("set remux_finalization_json: %v", err)
	}

	states, err := repo.ListAnimeStatesByHashes(ctx, []string{"h-prog", "h-clamp", "h-staged", "h-bad", "h-empty"})
	if err != nil {
		t.Fatalf("ListAnimeStatesByHashes: %v", err)
	}
	for _, tc := range []struct {
		hash      string
		completed int
		total     int
	}{
		{"h-prog", 2, 3},
		{"h-clamp", 1, 1},
		{"h-staged", 3, 3},
		{"h-bad", 0, 0},
		{"h-empty", 0, 0},
	} {
		st := states[tc.hash]
		if st.RemuxCompletedEpisodes != tc.completed || st.RemuxTotalEpisodes != tc.total {
			t.Fatalf("%s progress = %d/%d, want %d/%d", tc.hash, st.RemuxCompletedEpisodes, st.RemuxTotalEpisodes, tc.completed, tc.total)
		}
	}
}

func TestRepositoryDeletePendingByHash(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()
	seedPendingAndAppliedRecords(t, repo)

	for _, tc := range []struct {
		category domain.DownloadCategory
		pending  string
		applied  string
	}{
		{domain.CategorySerial, "hs-pending", "hs-applied"},
		{domain.CategoryKino, "hk-pending", "hk-applied"},
		{domain.CategoryAnime, "ha-pending", "ha-applied"},
	} {
		if err := repo.DeletePendingByHash(ctx, tc.category, tc.pending); err != nil {
			t.Fatalf("DeletePendingByHash(%s, pending): %v", tc.category, err)
		}
		if err := repo.DeletePendingByHash(ctx, tc.category, tc.applied); err != nil {
			t.Fatalf("DeletePendingByHash(%s, applied): %v", tc.category, err)
		}
		if err := repo.DeletePendingByHash(ctx, tc.category, "non-existent"); err != nil {
			t.Fatalf("DeletePendingByHash(%s, non-existent): %v", tc.category, err)
		}
	}

	if _, err := repo.GetSerialByHash(ctx, "hs-pending"); err == nil {
		t.Fatal("pending serial was not deleted")
	}
	if _, err := repo.GetSerialByHash(ctx, "hs-applied"); err != nil {
		t.Fatalf("applied serial was unexpectedly deleted: %v", err)
	}

	if _, err := repo.GetKinoByHash(ctx, "hk-pending"); err == nil {
		t.Fatal("pending kino was not deleted")
	}
	if _, err := repo.GetKinoByHash(ctx, "hk-applied"); err != nil {
		t.Fatalf("applied kino was unexpectedly deleted: %v", err)
	}

	if _, err := repo.GetAnimeByHash(ctx, "ha-pending"); err == nil {
		t.Fatal("pending anime was not deleted")
	}
	if _, err := repo.GetAnimeByHash(ctx, "ha-applied"); err != nil {
		t.Fatalf("applied anime was unexpectedly deleted: %v", err)
	}

	if err := repo.DeletePendingByHash(ctx, domain.DownloadCategory("unknown"), "any"); err == nil {
		t.Fatal("expected error for unsupported content type")
	}
}

func seedPendingAndAppliedRecords(t *testing.T, repo *Repository) {
	t.Helper()
	ctx := t.Context()
	if err := repo.SaveSerial(ctx, &domain.Serial{
		ID: "s-pending", TorrentHash: "hs-pending", Title: "Pending Serial",
		DetectedParts: []string{"01"}, Mode: "auto", Applied: false, SavePath: "/dl/s1",
	}); err != nil {
		t.Fatalf("SaveSerial pending: %v", err)
	}
	if err := repo.SaveSerial(ctx, &domain.Serial{
		ID: "s-applied", TorrentHash: "hs-applied", Title: "Applied Serial",
		DetectedParts: []string{"01"}, Mode: "auto", Applied: true, SavePath: "/dl/s2",
	}); err != nil {
		t.Fatalf("SaveSerial applied: %v", err)
	}
	if err := repo.SaveKino(ctx, &domain.Kino{
		ID: "k-pending", TorrentHash: "hk-pending", Title: "Pending Movie",
		DetectedParts: []string{"2024"}, Mode: "auto", Applied: false, SavePath: "/dl/k1",
	}); err != nil {
		t.Fatalf("SaveKino pending: %v", err)
	}
	if err := repo.SaveKino(ctx, &domain.Kino{
		ID: "k-applied", TorrentHash: "hk-applied", Title: "Applied Movie",
		DetectedParts: []string{"2024"}, Mode: "auto", Applied: true, SavePath: "/dl/k2",
	}); err != nil {
		t.Fatalf("SaveKino applied: %v", err)
	}
	if err := repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-pending", TorrentHash: "ha-pending", Title: "Pending Anime", Season: 1,
		DetectedParts: []string{"01"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
		ProcessingStatus: string(domain.StatusFailed), ProcessingError: "boom", Applied: false, SavePath: "/dl/a1",
	}); err != nil {
		t.Fatalf("SaveAnime pending: %v", err)
	}
	if err := repo.SaveAnime(ctx, &domain.Anime{
		ID: "a-applied", TorrentHash: "ha-applied", Title: "Applied Anime", Season: 1,
		DetectedParts: []string{"01"}, Strategy: string(domain.StrategyRemux), Mode: "auto",
		ProcessingStatus: string(domain.StatusCompleted), Applied: true, SavePath: "/dl/a2",
	}); err != nil {
		t.Fatalf("SaveAnime applied: %v", err)
	}
}

func TestRepositoryDeletePendingByHashCleansCheckpointsAndExternalArtifacts(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()
	seedPendingAndAppliedRecords(t, repo)

	require.NoError(t, repo.UpsertRemuxEpisode(ctx, "ha-pending", domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber: 1, TargetName: "Pending - S01E01.mkv", TargetFilePath: "/media/p/1.mkv",
		VideoPath: "01.mkv", BuildFingerprint: "fp-p1", FileSize: 100,
	}))
	require.NoError(t, repo.UpsertRemuxEpisode(ctx, "ha-applied", domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber: 1, TargetName: "Applied - S01E01.mkv", TargetFilePath: "/media/a/1.mkv",
		VideoPath: "01.mkv", BuildFingerprint: "fp-a1", FileSize: 200,
	}))

	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime, TorrentHash: "ha-pending",
		Kind: domain.ArtifactRemuxEpisode, FilePath: "/media/p/1.mkv",
	}))
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime, TorrentHash: "ha-applied",
		Kind: domain.ArtifactRemuxEpisode, FilePath: "/media/a/1.mkv",
	}))
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategorySerial, TorrentHash: "hs-pending",
		Kind: domain.ArtifactNFOFile, FilePath: "/dl/s1/tvshow.nfo",
	}))
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategorySerial, TorrentHash: "hs-applied",
		Kind: domain.ArtifactNFOFile, FilePath: "/dl/s2/tvshow.nfo",
	}))

	require.NoError(t, repo.DeletePendingByHash(ctx, domain.CategoryAnime, "ha-pending"))
	require.NoError(t, repo.DeletePendingByHash(ctx, domain.CategoryAnime, "ha-applied"))
	require.NoError(t, repo.DeletePendingByHash(ctx, domain.CategorySerial, "hs-pending"))
	require.NoError(t, repo.DeletePendingByHash(ctx, domain.CategorySerial, "hs-applied"))

	// Pending anime checkpoints and artifacts must be deleted.
	var epCount int
	err := repo.store.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM anime_remux_episodes WHERE torrent_hash = 'ha-pending'`,
	).Scan(&epCount)
	require.NoError(t, err)
	require.Equal(t, 0, epCount)
	require.Empty(t, listExternalArtifactsForTest(t, repo, domain.CategoryAnime, "ha-pending"))
	require.Empty(t, listExternalArtifactsForTest(t, repo, domain.CategorySerial, "hs-pending"))

	// Applied records must retain their checkpoints and external artifacts.
	err = repo.store.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM anime_remux_episodes WHERE torrent_hash = 'ha-applied'`,
	).Scan(&epCount)
	require.NoError(t, err)
	require.Equal(t, 1, epCount)
	require.Len(t, listExternalArtifactsForTest(t, repo, domain.CategoryAnime, "ha-applied"), 1)
	require.Len(t, listExternalArtifactsForTest(t, repo, domain.CategorySerial, "hs-applied"), 1)
}

func TestRepositoryDeletePendingByHashProtectsProcessingAndPreparedFinalizationAnime(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	err := repo.SaveAnime(ctx, &domain.Anime{
		ID:               "a-proc",
		TorrentHash:      "ha-proc",
		Title:            "Processing Anime",
		Season:           1,
		DetectedParts:    []string{"01"},
		Strategy:         string(domain.StrategyRemux),
		Mode:             "auto",
		ProcessingStatus: string(domain.StatusProcessing),
		Applied:          false,
		SavePath:         "/dl/aproc",
	})
	require.NoError(t, err)
	require.NoError(t, repo.UpsertRemuxEpisode(ctx, "ha-proc", domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber: 1, TargetName: "Proc - S01E01.mkv", TargetFilePath: "/media/proc/1.mkv",
		VideoPath: "01.mkv", BuildFingerprint: "fp-proc-1", FileSize: 100,
	}))
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime, TorrentHash: "ha-proc",
		Kind: domain.ArtifactRemuxEpisode, FilePath: "/media/proc/1.mkv",
	}))

	err = repo.SaveAnime(ctx, &domain.Anime{
		ID:               "a-staged",
		TorrentHash:      "ha-staged",
		Title:            "Staged Anime",
		Season:           1,
		DetectedParts:    []string{"01"},
		Strategy:         string(domain.StrategyRemux),
		Mode:             "auto",
		ProcessingStatus: string(domain.StatusFailed),
		Applied:          false,
		SavePath:         "/dl/astaged",
	})
	require.NoError(t, err)
	_, err = repo.store.ExecContext(ctx,
		`UPDATE anime SET remux_finalization_json = '{"stage":"prepared"}' WHERE torrent_hash = 'ha-staged'`,
	)
	require.NoError(t, err)
	require.NoError(t, repo.UpsertRemuxEpisode(ctx, "ha-staged", domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber: 1, TargetName: "Staged - S01E01.mkv", TargetFilePath: "/media/staged/1.mkv",
		VideoPath: "01.mkv", BuildFingerprint: "fp-staged-1", FileSize: 200,
	}))
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime, TorrentHash: "ha-staged",
		Kind: domain.ArtifactRemuxEpisode, FilePath: "/media/staged/1.mkv",
	}))

	require.NoError(t, repo.DeletePendingByHash(ctx, domain.CategoryAnime, "ha-proc"))
	require.NoError(t, repo.DeletePendingByHash(ctx, domain.CategoryAnime, "ha-staged"))

	procRow, err := repo.GetAnimeByHash(ctx, "ha-proc")
	require.NoError(t, err)
	require.NotNil(t, procRow)
	require.Len(t, listExternalArtifactsForTest(t, repo, domain.CategoryAnime, "ha-proc"), 1)

	stagedRow, err := repo.GetAnimeByHash(ctx, "ha-staged")
	require.NoError(t, err)
	require.NotNil(t, stagedRow)
	require.Len(t, listExternalArtifactsForTest(t, repo, domain.CategoryAnime, "ha-staged"), 1)

	var epCount int
	err = repo.store.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM anime_remux_episodes WHERE torrent_hash IN ('ha-proc', 'ha-staged')`,
	).Scan(&epCount)
	require.NoError(t, err)
	require.Equal(t, 2, epCount)
}
