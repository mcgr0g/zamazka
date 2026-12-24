package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func testHistoryFact(title string) *domain.EnrichmentFact {
	completedAt := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	identity := domain.FileIdentity{DeviceID: 11, Inode: 22, Size: 33, ModTimeUnixNano: 44}
	return &domain.EnrichmentFact{
		CompletedAt: completedAt,
		Category:    "series-enriched",
		Steps:       []string{"rename files", "set category"},
		SourcePath:  "/downloads/" + title,
		TargetPath:  "/media/" + title,
		Summary: domain.HistorySummaryData{
			Title:           title,
			Subtitle:        "S01",
			BasePath:        "/media/" + title,
			EpisodeCount:    2,
			FirstTargetName: title + " - S01E01.mkv",
			LastTargetName:  title + " - S01E02.mkv",
			HasNFO:          true,
		},
		Renames: []domain.HistoryRename{
			{SourceName: "raw-01.mkv", TargetName: title + " - S01E01.mkv"},
			{SourceName: "raw-02.mkv", TargetName: title + " - S01E02.mkv"},
		},
		Files: []domain.HistoryFactFile{
			{Kind: domain.ArtifactNFOFile, Path: "/media/" + title + "/tvshow.nfo", Identity: identity},
		},
		Scopes: []domain.HistoryScope{{
			Root: "/media/" + title,
			Paths: []domain.HistoryPath{
				{Path: "/media/" + title + "/tvshow.nfo", Kind: domain.ArtifactNFOFile, Identity: identity},
			},
			PrivateDirs: []string{"/media/" + title},
		}},
	}
}

func testKinoRow(id, hash, title string) *domain.Kino {
	return &domain.Kino{
		ID:          id,
		TorrentHash: hash,
		Title:       title,
		Mode:        "auto",
		SavePath:    "/downloads/" + title,
	}
}

func testSerialRow(id, hash, title string) *domain.Serial {
	return &domain.Serial{
		ID:          id,
		TorrentHash: hash,
		Title:       title,
		Mode:        "auto",
		SavePath:    "/downloads/" + title,
	}
}

func testAnimeRow(id, hash, title, strategy string) *domain.Anime {
	return &domain.Anime{
		ID:               id,
		TorrentHash:      hash,
		Title:            title,
		Season:           1,
		Strategy:         strategy,
		Mode:             "auto",
		ProcessingStatus: string(domain.StatusProcessing),
		SavePath:         "/downloads/" + title,
		TargetPath:       "/media/" + title,
	}
}

func TestRepositoryPublishesAndListsCompletedHistory(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	kinoKey, err := repo.SaveCompletedKino(ctx, testKinoRow("kino-1", "hash-kino", "Film"), testHistoryFact("Film"))
	require.NoError(t, err)
	serialKey, err := repo.SaveCompletedSerial(ctx, testSerialRow("serial-1", "hash-serial", "Show"), testHistoryFact("Show"))
	require.NoError(t, err)
	require.Equal(t, domain.CategoryKino, kinoKey.ContentType)
	require.Equal(t, "kino-1", kinoKey.ID)
	require.Equal(t, "serial-1", serialKey.ID)

	kinoItems, err := repo.ListCompleted(ctx, domain.CategoryKino)
	require.NoError(t, err)
	require.Len(t, kinoItems, 1)
	require.Equal(t, "Film", kinoItems[0].Title)
	require.NotEmpty(t, kinoItems[0].Revision)

	serialItems, err := repo.ListCompleted(ctx, domain.CategorySerial)
	require.NoError(t, err)
	require.Len(t, serialItems, 1)
	require.Equal(t, "Show", serialItems[0].Title)

	animeItems, err := repo.ListCompleted(ctx, domain.CategoryAnime)
	require.NoError(t, err)
	require.Empty(t, animeItems)

	entry, err := repo.GetCompleted(ctx, kinoKey)
	require.NoError(t, err)
	require.Equal(t, domain.HistoryReportVersion, entry.Fact.ReportVersion)
	require.Equal(t, "Film", entry.Summary.Title)
	require.Equal(t, kinoItems[0].Revision, entry.Summary.Revision)
	require.Len(t, entry.Fact.Renames, 2)
	require.Len(t, entry.Artifacts, 1)
	require.Equal(t, domain.ArtifactNFOFile, entry.Artifacts[0].Kind)
	require.Equal(t, domain.FileIdentity{DeviceID: 11, Inode: 22, Size: 33, ModTimeUnixNano: 44}, entry.Artifacts[0].Identity)
}

func TestRepositoryCompletedHistoryExcludesUnpublishedRows(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	require.NoError(t, repo.SaveKino(ctx, testKinoRow("kino-1", "hash-kino", "Film")))
	require.NoError(t, repo.SaveAnime(ctx, testAnimeRow("anime-1", "hash-anime", "Anime", string(domain.StrategyFlatRename))))

	items, err := repo.ListCompleted(ctx, domain.CategoryKino)
	require.NoError(t, err)
	require.Empty(t, items)

	animeItems, err := repo.ListCompleted(ctx, domain.CategoryAnime)
	require.NoError(t, err)
	require.Empty(t, animeItems)

	_, err = repo.GetCompleted(ctx, domain.HistoryKey{ContentType: domain.CategoryKino, ID: "kino-1"})
	require.ErrorIs(t, err, domain.ErrHistoryNotFound)
}

func TestRepositoryFlatRenamePublicationReplacesArtifacts(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	row := testAnimeRow("anime-1", "hash-anime", "Anime", string(domain.StrategyFlatRename))
	fact := testHistoryFact("Anime")
	fact.Summary.Strategy = domain.StrategyFlatRename
	artifacts := []domain.ExternalArtifact{{
		ContentType: domain.CategoryAnime,
		TorrentHash: row.TorrentHash,
		Kind:        domain.ArtifactIgnoreFile,
		FilePath:    "/downloads/Anime/.ignore",
		Identity:    domain.FileIdentity{Size: 5, ModTimeUnixNano: 6},
	}}

	key, err := repo.SaveCompletedFlatRename(ctx, row, fact, artifacts)
	require.NoError(t, err)
	require.Equal(t, "anime-1", key.ID)

	items, err := repo.ListCompleted(ctx, domain.CategoryAnime)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, domain.StrategyFlatRename, items[0].Strategy)

	entry, err := repo.GetCompleted(ctx, key)
	require.NoError(t, err)
	require.Equal(t, domain.HistoryReportVersion, entry.Fact.ReportVersion)
	require.Len(t, entry.Artifacts, 1)
	require.Equal(t, domain.ArtifactIgnoreFile, entry.Artifacts[0].Kind)
}

func TestRepositoryRemuxStagePublicationAndReset(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	row := testAnimeRow("anime-1", "hash-anime", "Anime", string(domain.StrategyRemux))
	row.ProcessingStatus = string(domain.StatusProcessing)
	require.NoError(t, repo.SaveAnime(ctx, row))

	fact := testHistoryFact("Anime")
	fact.Summary.Strategy = domain.StrategyRemux
	fact.Files = []domain.HistoryFactFile{{
		Kind:     domain.ArtifactRemuxEpisode,
		Path:     "/media/Anime/Anime - S01E01.mkv",
		Identity: domain.FileIdentity{DeviceID: 1, Inode: 2, Size: 3, ModTimeUnixNano: 4},
	}}

	stageID, err := repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{
		TorrentHash: row.TorrentHash,
		Tag:         "zamazano",
		Fact:        *fact,
	})
	require.NoError(t, err)
	require.NotEmpty(t, stageID)

	// Подготовленная стадия не попадает в историю.
	items, err := repo.ListCompleted(ctx, domain.CategoryAnime)
	require.NoError(t, err)
	require.Empty(t, items)

	states, err := repo.ListAnimeStatesByHashes(ctx, []string{row.TorrentHash})
	require.NoError(t, err)
	require.True(t, states[row.TorrentHash].HasPreparedFinalization)

	// Вторая стадия для того же хеша отклоняется.
	_, err = repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{TorrentHash: row.TorrentHash, Fact: *fact})
	require.ErrorIs(t, err, domain.ErrHistoryRemuxStageConflict)

	staged, err := repo.GetRemuxFinalization(ctx, row.TorrentHash)
	require.NoError(t, err)
	require.Equal(t, stageID, staged.ID)
	require.Equal(t, "zamazano", staged.Tag)

	require.NoError(t, repo.UpsertRemuxEpisode(ctx, row.TorrentHash, domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber:    1,
		TargetName:       "Anime - S01E01.mkv",
		TargetFilePath:   "/media/anime/Anime/Season 01/Anime - S01E01.mkv",
		VideoPath:        "Show/ep01.mkv",
		BuildFingerprint: "fp-ep1",
		FileSize:         1024,
	}))

	key, err := repo.PublishRemuxCompletion(ctx, stageID, domain.RemuxTagAssigned)
	require.NoError(t, err)
	require.Equal(t, "anime-1", key.ID)

	var epCount int
	require.NoError(t, repo.store.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM anime_remux_episodes WHERE torrent_hash = ?`, row.TorrentHash,
	).Scan(&epCount))
	require.Zero(t, epCount)

	published, err := repo.GetRemuxFinalization(ctx, row.TorrentHash)
	require.NoError(t, err)
	require.Nil(t, published)

	items, err = repo.ListCompleted(ctx, domain.CategoryAnime)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, domain.StrategyRemux, items[0].Strategy)
	require.True(t, items[0].TagAssigned)

	entry, err := repo.GetCompleted(ctx, key)
	require.NoError(t, err)
	require.Equal(t, domain.HistoryReportVersion, entry.Fact.ReportVersion)

	// Повторная публикация того же ID невозможна.
	_, err = repo.PublishRemuxCompletion(ctx, stageID, domain.RemuxTagAssigned)
	require.ErrorIs(t, err, domain.ErrHistoryRemuxStageConflict)
}

func TestRepositoryRemuxStageReset(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	row := testAnimeRow("anime-1", "hash-anime", "Anime", string(domain.StrategyRemux))
	require.NoError(t, repo.SaveAnime(ctx, row))

	fact := testHistoryFact("Anime")
	fact.Summary.Strategy = domain.StrategyRemux
	stageID, err := repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{TorrentHash: row.TorrentHash, Fact: *fact})
	require.NoError(t, err)

	result, err := repo.ResetRemuxCompletion(ctx, stageID)
	require.NoError(t, err)
	require.Equal(t, domain.RemuxResetCompleted, result.Outcome)

	after, err := repo.GetAnimeByHash(ctx, row.TorrentHash)
	require.NoError(t, err)
	require.Equal(t, string(domain.StatusFailed), after.ProcessingStatus)

	missing, err := repo.ResetRemuxCompletion(ctx, stageID)
	require.NoError(t, err)
	require.Equal(t, domain.RemuxResetMissing, missing.Outcome)

	_, err = repo.PublishRemuxCompletion(ctx, stageID, domain.RemuxTagAssigned)
	require.ErrorIs(t, err, domain.ErrHistoryRemuxStageConflict)

	// Сброс освобождает стадию для новой подготовки.
	newID, err := repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{TorrentHash: row.TorrentHash, Fact: *fact})
	require.NoError(t, err)
	require.NotEqual(t, stageID, newID)
}

func TestRepositoryRemuxStageResetRestoresSupersededArtifacts(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	row := testAnimeRow("anime-reset-sup", "hash-reset-sup", "New Title", string(domain.StrategyRemux))
	require.NoError(t, repo.SaveAnime(ctx, row))

	oldEp := "/media/anime/Old Title/Season 01/Old Title - S01E01.mkv"
	oldIdentity := domain.FileIdentity{DeviceID: 1, Inode: 42, Size: 2048, ModTimeUnixNano: 1700000000}
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime,
		TorrentHash: row.TorrentHash,
		Kind:        domain.ArtifactRemuxEpisode,
		FilePath:    oldEp,
		Identity:    oldIdentity,
	}))

	newEp := "/media/anime/New Title/Season 01/New Title - S01E01.mkv"
	fact := testHistoryFact("New Title")
	fact.Summary.Strategy = domain.StrategyRemux
	fact.Files = []domain.HistoryFactFile{{
		Kind:     domain.ArtifactRemuxEpisode,
		Path:     newEp,
		Identity: domain.FileIdentity{DeviceID: 1, Inode: 99, Size: 4096, ModTimeUnixNano: 1700000100},
	}}
	stageID, err := repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{
		TorrentHash: row.TorrentHash,
		Fact:        *fact,
		SupersededScopes: []domain.HistoryScope{{
			Root:      "/media/anime",
			MediaRoot: "/media/anime",
			Paths: []domain.HistoryPath{{
				Path:     oldEp,
				Kind:     domain.ArtifactRemuxEpisode,
				Identity: oldIdentity,
			}},
		}},
	})
	require.NoError(t, err)

	// Пока стадия активна, в external_files только новый файл.
	during, err := repo.ListExternalArtifacts(ctx, domain.CategoryAnime, row.TorrentHash)
	require.NoError(t, err)
	require.Len(t, during, 1)
	require.Equal(t, newEp, during[0].FilePath)

	res, err := repo.ResetRemuxCompletion(ctx, stageID)
	require.NoError(t, err)
	require.Equal(t, domain.RemuxResetCompleted, res.Outcome)

	// После сброса замещённый файл восстановлен в external_files с полной идентичностью.
	restored, err := repo.ListExternalArtifacts(ctx, domain.CategoryAnime, row.TorrentHash)
	require.NoError(t, err)
	var foundOld bool
	for _, art := range restored {
		if art.FilePath == oldEp {
			foundOld = true
			require.Equal(t, domain.ArtifactRemuxEpisode, art.Kind)
			require.Equal(t, oldIdentity, art.Identity)
		}
	}
	require.True(t, foundOld, "expected superseded artifact %s to be restored after reset", oldEp)
}

func TestRepositoryStartupRecoveryKeepsPreparedFinalization(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	prepared := testAnimeRow("anime-1", "hash-prepared", "Prepared", string(domain.StrategyRemux))
	prepared.ProcessingStatus = string(domain.StatusProcessing)
	require.NoError(t, repo.SaveAnime(ctx, prepared))
	fact := testHistoryFact("Prepared")
	_, err := repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{TorrentHash: prepared.TorrentHash, Fact: *fact})
	require.NoError(t, err)

	interrupted := testAnimeRow("anime-2", "hash-interrupted", "Interrupted", string(domain.StrategyRemux))
	interrupted.ProcessingStatus = string(domain.StatusProcessing)
	require.NoError(t, repo.SaveAnime(ctx, interrupted))

	recovered, err := repo.RecoverStaleAnimeProcessing(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(1), recovered)

	kept, err := repo.GetAnimeByHash(ctx, prepared.TorrentHash)
	require.NoError(t, err)
	require.Equal(t, string(domain.StatusProcessing), kept.ProcessingStatus)

	failed, err := repo.GetAnimeByHash(ctx, interrupted.TorrentHash)
	require.NoError(t, err)
	require.Equal(t, string(domain.StatusFailed), failed.ProcessingStatus)
}

func TestRepositoryRemoveCompletedRemovesDependents(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	row := testAnimeRow("anime-1", "hash-anime", "Anime", string(domain.StrategyFlatRename))
	fact := testHistoryFact("Anime")
	fact.Summary.Strategy = domain.StrategyFlatRename
	artifacts := []domain.ExternalArtifact{{
		ContentType: domain.CategoryAnime,
		TorrentHash: row.TorrentHash,
		Kind:        domain.ArtifactIgnoreFile,
		FilePath:    "/downloads/Anime/.ignore",
	}}
	key, err := repo.SaveCompletedFlatRename(ctx, row, fact, artifacts)
	require.NoError(t, err)

	require.NoError(t, repo.UpsertRemuxEpisode(ctx, row.TorrentHash, domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber: 1, TargetName: "Anime - S01E01", TargetFilePath: "/media/Anime/Anime - S01E01.mkv",
	}))

	entry, err := repo.GetCompleted(ctx, key)
	require.NoError(t, err)

	byPathBefore, err := repo.FindAnimeByPath(ctx, row.SavePath)
	require.NoError(t, err)
	require.NotNil(t, byPathBefore)

	err = repo.RemoveCompleted(ctx, key, "stale-revision")
	require.ErrorIs(t, err, domain.ErrHistoryRevisionConflict)

	require.NoError(t, repo.RemoveCompleted(ctx, key, entry.Summary.Revision))

	items, err := repo.ListCompleted(ctx, domain.CategoryAnime)
	require.NoError(t, err)
	require.Empty(t, items)

	byPathAfter, err := repo.FindAnimeByPath(ctx, row.SavePath)
	require.NoError(t, err)
	require.Nil(t, byPathAfter)

	_, err = repo.GetCompleted(ctx, key)
	require.ErrorIs(t, err, domain.ErrHistoryNotFound)

	artifactsLeft, err := repo.ListExternalArtifacts(ctx, domain.CategoryAnime, row.TorrentHash)
	require.NoError(t, err)
	require.Empty(t, artifactsLeft)

	checkpoint, err := repo.GetIncompleteRemux(ctx, row.TorrentHash)
	require.NoError(t, err)
	require.Nil(t, checkpoint)
}
