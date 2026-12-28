package db

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func TestAnimePosterURLSchemaAndPersistence(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	// Стартовая схема содержит poster_url с NOT NULL DEFAULT ''.
	var found bool
	var notNull int
	var dflt sql.NullString
	rows, err := repo.store.QueryContext(ctx, "PRAGMA table_info(anime)")
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cid, pk int
		var name, colType string
		require.NoError(t, rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk))
		if name == "poster_url" {
			found = true
			require.Equal(t, 1, notNull)
			require.True(t, dflt.Valid)
			require.Equal(t, "''", dflt.String)
		}
	}
	require.NoError(t, rows.Err())
	require.True(t, found, "missing column poster_url in anime")

	// SaveAnime / GetAnimeByHash сохраняют и читают poster_url.
	row := testAnimeRow("anime-poster", "hash-anime-poster", "Frieren", string(domain.StrategyRemux))
	row.PosterURL = "https://example.com/frieren.jpg"
	require.NoError(t, repo.SaveAnime(ctx, row))

	loaded, err := repo.GetAnimeByHash(ctx, row.TorrentHash)
	require.NoError(t, err)
	require.Equal(t, "https://example.com/frieren.jpg", loaded.PosterURL)

	// SaveCompletedFlatRename тоже сохраняет poster_url.
	flat := testAnimeRow("anime-flat-poster", "hash-flat-poster", "Dungeon", string(domain.StrategyFlatRename))
	flat.PosterURL = "https://example.com/dungeon.png"
	flat.CustomPattern = `Ep(?P<ep>\d+)`
	fact := testHistoryFact("Dungeon")
	fact.Summary.Strategy = domain.StrategyFlatRename
	key, err := repo.SaveCompletedFlatRename(ctx, flat, fact, nil)
	require.NoError(t, err)

	rec, err := repo.GetCompletedForPostActions(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "https://example.com/dungeon.png", rec.PosterURL)
	require.Equal(t, `Ep(?P<ep>\d+)`, rec.CustomPattern)
}

func TestPostActionsKinoGetAndUpdate(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	row := testKinoRow("kino-pa", "hash-kino-pa", "Old Film")
	row.Year = "2020"
	row.Mode = "auto"
	row.CustomPattern = ""
	row.PosterURL = "https://example.com/old.jpg"
	row.PlanJSON = `{"input_snapshot":{"files":["raw-film.mkv"]}}`
	row.PlanDigest = "sha256:plan-kino"

	fact := testHistoryFact("Old Film")
	fact.MovieVersion = "Director's Cut"
	fact.Renames = []domain.HistoryRename{{SourceName: "raw-film.mkv", TargetName: "Old Film (2020).mkv"}}
	fact.Files = []domain.HistoryFactFile{{
		Kind:     domain.ArtifactPosterFile,
		Path:     "/downloads/Old Film/poster.jpg",
		Identity: domain.FileIdentity{DeviceID: 1, Inode: 10, Size: 100, ModTimeUnixNano: 1000},
	}}

	key, err := repo.SaveCompletedKino(ctx, row, fact)
	require.NoError(t, err)

	rec, err := repo.GetCompletedForPostActions(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "Old Film", rec.Title)
	require.Equal(t, "2020", rec.Year)
	require.Equal(t, "Director's Cut", rec.MovieVersion)
	require.Equal(t, "auto", rec.Mode)
	require.Equal(t, "https://example.com/old.jpg", rec.PosterURL)
	require.Equal(t, row.SavePath, rec.SavePath)
	require.Equal(t, row.PlanJSON, rec.PlanJSON)
	require.Equal(t, row.PlanDigest, rec.PlanDigest)
	require.Len(t, rec.Completed.Artifacts, 1)

	updatedFact := rec.Completed.Fact
	updatedFact.MovieVersion = "Extended"
	updatedFact.Summary.Title = "New Film"
	updatedFact.Summary.Subtitle = "2024"
	updatedFact.Summary.HasPoster = true
	updatedFact.Renames = []domain.HistoryRename{{SourceName: "raw-film.mkv", TargetName: "New Film (2024) - Extended.mkv"}}

	newPosterID := domain.FileIdentity{DeviceID: 2, Inode: 20, Size: 2048, ModTimeUnixNano: 2000}
	err = repo.UpdateCompletedPostActions(ctx, &domain.PostActionDBUpdate{
		Key:              key,
		ExpectedRevision: rec.Completed.Summary.Revision,
		NewRevision:      domain.HistoryRevision("rev-kino-2"),
		Title:            "New Film",
		Year:             "2024",
		Mode:             "manual",
		CustomPattern:    `(?P<title>.+)\.(?P<year>\d{4})`,
		PosterURL:        "https://example.com/new.png",
		Fact:             updatedFact,
		RemoveArtifactPaths: []string{
			"/downloads/Old Film/poster.jpg",
		},
		UpsertArtifacts: []domain.ExternalArtifact{{
			ContentType: domain.CategoryKino,
			TorrentHash: row.TorrentHash,
			Kind:        domain.ArtifactPosterFile,
			FilePath:    "/downloads/Old Film/poster.png",
			Identity:    newPosterID,
		}},
	})
	require.NoError(t, err)

	after, err := repo.GetCompletedForPostActions(ctx, key)
	require.NoError(t, err)
	require.Equal(t, domain.HistoryRevision("rev-kino-2"), after.Completed.Summary.Revision)
	require.Equal(t, domain.HistoryRevision("rev-kino-2"), after.Completed.Fact.Revision)
	require.Equal(t, "New Film", after.Title)
	require.Equal(t, "2024", after.Year)
	require.Equal(t, "Extended", after.MovieVersion)
	require.Equal(t, "manual", after.Mode)
	require.Equal(t, `(?P<title>.+)\.(?P<year>\d{4})`, after.CustomPattern)
	require.Equal(t, "https://example.com/new.png", after.PosterURL)
	require.Equal(t, "New Film", after.Completed.Summary.Title)
	require.Equal(t, row.PlanJSON, after.PlanJSON)
	require.Equal(t, row.PlanDigest, after.PlanDigest)
	require.Equal(t, "raw-film.mkv", after.Completed.Fact.Renames[0].SourceName)
	require.Equal(t, "New Film (2024) - Extended.mkv", after.Completed.Fact.Renames[0].TargetName)
	require.Len(t, after.Completed.Artifacts, 1)
	require.Equal(t, "/downloads/Old Film/poster.png", after.Completed.Artifacts[0].FilePath)
	require.Equal(t, newPosterID, after.Completed.Artifacts[0].Identity)
}

func TestPostActionsSerialGetUpdateAndArtifactDelta(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	row := testSerialRow("serial-pa", "hash-serial-pa", "Old Show")
	row.PlanJSON = `{"input_snapshot":{"files":["s01e01.raw.mkv"]}}`
	row.PlanDigest = "sha256:plan-serial"

	oldPosterID := domain.FileIdentity{DeviceID: 3, Inode: 30, Size: 300, ModTimeUnixNano: 3000}
	keepIgnoreID := domain.FileIdentity{DeviceID: 3, Inode: 31, Size: 10, ModTimeUnixNano: 3001}
	fact := testHistoryFact("Old Show")
	fact.Renames = []domain.HistoryRename{{SourceName: "s01e01.raw.mkv", TargetName: "Old Show - S01E01.mkv"}}
	fact.Files = []domain.HistoryFactFile{
		{Kind: domain.ArtifactPosterFile, Path: "/downloads/Old Show/poster.jpg", Identity: oldPosterID},
		{Kind: domain.ArtifactIgnoreFile, Path: "/downloads/Old Show/.ignore", Identity: keepIgnoreID},
	}

	key, err := repo.SaveCompletedSerial(ctx, row, fact)
	require.NoError(t, err)

	rec, err := repo.GetCompletedForPostActions(ctx, key)
	require.NoError(t, err)
	require.Len(t, rec.Completed.Artifacts, 2)

	updatedPosterID := domain.FileIdentity{DeviceID: 3, Inode: 30, Size: 999, ModTimeUnixNano: 4000}
	nfoID := domain.FileIdentity{DeviceID: 3, Inode: 32, Size: 256, ModTimeUnixNano: 4001}
	updatedFact := rec.Completed.Fact
	updatedFact.Summary.Title = "New Show"
	updatedFact.Summary.HasPoster = true
	updatedFact.Summary.HasNFO = true
	updatedFact.Renames = []domain.HistoryRename{{SourceName: "s01e01.raw.mkv", TargetName: "New Show - S01E01.mkv"}}

	err = repo.UpdateCompletedPostActions(ctx, &domain.PostActionDBUpdate{
		Key:              key,
		ExpectedRevision: rec.Completed.Summary.Revision,
		NewRevision:      domain.HistoryRevision("rev-serial-2"),
		Title:            "New Show",
		Mode:             "manual",
		CustomPattern:    `(?P<ep>\d{2})`,
		PosterURL:        "https://example.com/show.jpg",
		Fact:             updatedFact,
		UpsertArtifacts: []domain.ExternalArtifact{
			{
				ContentType: domain.CategorySerial,
				TorrentHash: row.TorrentHash,
				Kind:        domain.ArtifactPosterFile,
				FilePath:    "/downloads/Old Show/poster.jpg",
				Identity:    updatedPosterID,
			},
			{
				ContentType: domain.CategorySerial,
				TorrentHash: row.TorrentHash,
				Kind:        domain.ArtifactNFOFile,
				FilePath:    "/downloads/Old Show/New Show - S01E01.nfo",
				Identity:    nfoID,
			},
		},
	})
	require.NoError(t, err)

	after, err := repo.GetCompletedForPostActions(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "New Show", after.Title)
	require.Equal(t, "manual", after.Mode)
	require.Equal(t, `(?P<ep>\d{2})`, after.CustomPattern)
	require.Equal(t, "https://example.com/show.jpg", after.PosterURL)
	require.Equal(t, row.PlanJSON, after.PlanJSON)
	require.Equal(t, row.PlanDigest, after.PlanDigest)
	require.Equal(t, "s01e01.raw.mkv", after.Completed.Fact.Renames[0].SourceName)

	byPath := make(map[string]domain.ExternalArtifact, len(after.Completed.Artifacts))
	for i := range after.Completed.Artifacts {
		art := after.Completed.Artifacts[i]
		byPath[art.FilePath] = art
	}
	require.Len(t, byPath, 3)
	require.Equal(t, updatedPosterID, byPath["/downloads/Old Show/poster.jpg"].Identity)
	require.Equal(t, keepIgnoreID, byPath["/downloads/Old Show/.ignore"].Identity)
	require.Equal(t, domain.ArtifactNFOFile, byPath["/downloads/Old Show/New Show - S01E01.nfo"].Kind)
	require.Equal(t, nfoID, byPath["/downloads/Old Show/New Show - S01E01.nfo"].Identity)
}

func TestPostActionsAnimeFlatRenameAndRemux(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	// Flat rename
	flat := testAnimeRow("anime-flat-pa", "hash-flat-pa", "Old Flat", string(domain.StrategyFlatRename))
	flat.Season = 1
	flat.PlanJSON = `{"input_snapshot":{"files":["raw-01.mkv"]}}`
	flat.PlanDigest = "sha256:plan-flat"
	flatFact := testHistoryFact("Old Flat")
	flatFact.Summary.Strategy = domain.StrategyFlatRename
	flatFact.Renames = []domain.HistoryRename{{SourceName: "raw-01.mkv", TargetName: "Old Flat - S01E01.mkv"}}
	flatKey, err := repo.SaveCompletedFlatRename(ctx, flat, flatFact, nil)
	require.NoError(t, err)

	flatRec, err := repo.GetCompletedForPostActions(ctx, flatKey)
	require.NoError(t, err)
	require.Equal(t, domain.StrategyFlatRename, flatRec.Strategy)

	flatUpdated := flatRec.Completed.Fact
	flatUpdated.Summary.Title = "New Flat"
	flatUpdated.Renames = []domain.HistoryRename{{SourceName: "raw-01.mkv", TargetName: "New Flat - S02E01.mkv"}}
	err = repo.UpdateCompletedPostActions(ctx, &domain.PostActionDBUpdate{
		Key:              flatKey,
		ExpectedRevision: flatRec.Completed.Summary.Revision,
		NewRevision:      domain.HistoryRevision("rev-flat-2"),
		Title:            "New Flat",
		Season:           2,
		Mode:             "manual",
		CustomPattern:    `-(?P<ep>\d+)-`,
		PosterURL:        "https://example.com/flat.webp",
		TargetPath:       flat.TargetPath,
		Fact:             flatUpdated,
	})
	require.NoError(t, err)

	flatAfter, err := repo.GetCompletedForPostActions(ctx, flatKey)
	require.NoError(t, err)
	require.Equal(t, "New Flat", flatAfter.Title)
	require.Equal(t, 2, flatAfter.Season)
	require.Equal(t, "https://example.com/flat.webp", flatAfter.PosterURL)
	require.Equal(t, flat.PlanJSON, flatAfter.PlanJSON)
	require.Equal(t, flat.PlanDigest, flatAfter.PlanDigest)
	require.Equal(t, "raw-01.mkv", flatAfter.Completed.Fact.Renames[0].SourceName)

	// Remux: реальный жизненный цикл — чекпоинты записываются до публикации и очищаются PublishRemuxCompletion.
	remux := testAnimeRow("anime-remux-pa", "hash-remux-pa", "Old Remux", string(domain.StrategyRemux))
	remux.Season = 1
	remux.TargetPath = "/media/anime/Old Remux/Season 01"
	remux.PlanJSON = `{"input_snapshot":{"files":["src/ep01.mkv","src/ep02.mkv"]}}`
	remux.PlanDigest = "sha256:plan-remux"
	require.NoError(t, repo.SaveAnime(ctx, remux))

	require.NoError(t, repo.UpsertRemuxEpisode(ctx, remux.TorrentHash, domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber:    1,
		TargetName:       "Old Remux - S01E01.mkv",
		TargetFilePath:   "/media/anime/Old Remux/Season 01/Old Remux - S01E01.mkv",
		VideoPath:        "src/ep01.mkv",
		AudioPaths:       []string{"src/ep01.mka"},
		SubtitlePaths:    []string{"src/ep01.ass"},
		FontPaths:        []string{"src/fonts/font.ttf"},
		BuildFingerprint: "fp-1",
		FileSize:         1000,
	}))
	require.NoError(t, repo.UpsertRemuxEpisode(ctx, remux.TorrentHash, domain.AnimeCompletedEpisodeRecord{
		EpisodeNumber:    2,
		TargetName:       "Old Remux - S01E02.mkv",
		TargetFilePath:   "/media/anime/Old Remux/Season 01/Old Remux - S01E02.mkv",
		VideoPath:        "src/ep02.mkv",
		BuildFingerprint: "fp-2",
		FileSize:         2000,
	}))

	remuxFact := testHistoryFact("Old Remux")
	remuxFact.Summary.Strategy = domain.StrategyRemux
	remuxFact.TargetPath = remux.TargetPath
	remuxFact.Renames = []domain.HistoryRename{
		{SourceName: "src/ep01.mkv", TargetName: "Old Remux - S01E01.mkv"},
		{SourceName: "src/ep02.mkv", TargetName: "Old Remux - S01E02.mkv"},
	}
	remuxFact.Files = []domain.HistoryFactFile{
		{
			Kind:       domain.ArtifactRemuxEpisode,
			Path:       "/media/anime/Old Remux/Season 01/Old Remux - S01E01.mkv",
			SourcePath: "src/ep01.mkv",
			Identity:   domain.FileIdentity{Size: 1000, ModTimeUnixNano: 100},
		},
		{
			Kind:       domain.ArtifactRemuxEpisode,
			Path:       "/media/anime/Old Remux/Season 01/Old Remux - S01E02.mkv",
			SourcePath: "src/ep02.mkv",
			Identity:   domain.FileIdentity{Size: 2000, ModTimeUnixNano: 200},
		},
	}
	stageID, err := repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{
		TorrentHash: remux.TorrentHash,
		Tag:         "zamazano",
		Fact:        *remuxFact,
	})
	require.NoError(t, err)
	remuxKey, err := repo.PublishRemuxCompletion(ctx, stageID, domain.RemuxTagAssigned)
	require.NoError(t, err)

	var epCount int
	require.NoError(t, repo.store.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM anime_remux_episodes WHERE torrent_hash = ?`, remux.TorrentHash,
	).Scan(&epCount))
	require.Zero(t, epCount)

	remuxRec, err := repo.GetCompletedForPostActions(ctx, remuxKey)
	require.NoError(t, err)
	require.Equal(t, domain.StrategyRemux, remuxRec.Strategy)
	require.Len(t, remuxRec.Completed.Artifacts, 2)
	require.Equal(t, "src/ep01.mkv", remuxRec.Completed.Artifacts[0].SourcePath)

	// Обновление постера не затрагивает anime_remux_episodes.
	err = repo.UpdateCompletedPostActions(ctx, &domain.PostActionDBUpdate{
		Key:              remuxKey,
		ExpectedRevision: remuxRec.Completed.Summary.Revision,
		NewRevision:      domain.HistoryRevision("rev-remux-poster"),
		Title:            remuxRec.Title,
		Season:           remuxRec.Season,
		Mode:             remuxRec.Mode,
		CustomPattern:    remuxRec.CustomPattern,
		PosterURL:        "https://example.com/remux.jpg",
		TargetPath:       remuxRec.TargetPath,
		Fact:             remuxRec.Completed.Fact,
	})
	require.NoError(t, err)

	afterPoster, err := repo.GetCompletedForPostActions(ctx, remuxKey)
	require.NoError(t, err)
	require.NoError(t, repo.store.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM anime_remux_episodes WHERE torrent_hash = ?`, remux.TorrentHash,
	).Scan(&epCount))
	require.Zero(t, epCount)

	// Переименование обновляет метаданные и external_files, не создавая строк в anime_remux_episodes.
	remuxUpdated := afterPoster.Completed.Fact
	remuxUpdated.TargetPath = "/media/anime/New Remux/Season 02"
	remuxUpdated.Summary.Title = "New Remux"
	remuxUpdated.Renames = []domain.HistoryRename{
		{SourceName: "src/ep01.mkv", TargetName: "New Remux - S02E01.mkv"},
	}
	err = repo.UpdateCompletedPostActions(ctx, &domain.PostActionDBUpdate{
		Key:              remuxKey,
		ExpectedRevision: afterPoster.Completed.Summary.Revision,
		NewRevision:      domain.HistoryRevision("rev-remux-2"),
		Title:            "New Remux",
		Season:           2,
		Mode:             "manual",
		CustomPattern:    `ep(?P<ep>\d+)`,
		PosterURL:        "https://example.com/remux.jpg",
		TargetPath:       "/media/anime/New Remux/Season 02",
		Fact:             remuxUpdated,
		RemoveArtifactPaths: []string{
			"/media/anime/Old Remux/Season 01/Old Remux - S01E01.mkv",
			"/media/anime/Old Remux/Season 01/Old Remux - S01E02.mkv",
		},
		UpsertArtifacts: []domain.ExternalArtifact{{
			ContentType: domain.CategoryAnime,
			TorrentHash: remux.TorrentHash,
			Kind:        domain.ArtifactRemuxEpisode,
			FilePath:    "/media/anime/New Remux/Season 02/New Remux - S02E01.mkv",
			SourcePath:  "src/ep01.mkv",
			Identity:    domain.FileIdentity{Size: 1000, ModTimeUnixNano: 100},
		}},
	})
	require.NoError(t, err)

	remuxAfter, err := repo.GetCompletedForPostActions(ctx, remuxKey)
	require.NoError(t, err)
	require.Equal(t, "New Remux", remuxAfter.Title)
	require.Equal(t, 2, remuxAfter.Season)
	require.Equal(t, "/media/anime/New Remux/Season 02", remuxAfter.TargetPath)
	require.Equal(t, remux.PlanJSON, remuxAfter.PlanJSON)
	require.Equal(t, remux.PlanDigest, remuxAfter.PlanDigest)
	require.Equal(t, "src/ep01.mkv", remuxAfter.Completed.Fact.Renames[0].SourceName)
	require.Len(t, remuxAfter.Completed.Artifacts, 1)
	require.Equal(t, "/media/anime/New Remux/Season 02/New Remux - S02E01.mkv", remuxAfter.Completed.Artifacts[0].FilePath)
	require.Equal(t, "src/ep01.mkv", remuxAfter.Completed.Artifacts[0].SourcePath)

	require.NoError(t, repo.store.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM anime_remux_episodes WHERE torrent_hash = ?`, remux.TorrentHash,
	).Scan(&epCount))
	require.Zero(t, epCount)
}

func TestPostActionsRevisionConflictAndValidation(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	// Невалидные аргументы.
	_, err := repo.GetCompletedForPostActions(ctx, domain.HistoryKey{})
	require.ErrorIs(t, err, domain.ErrHistoryNotFound)

	err = repo.UpdateCompletedPostActions(ctx, nil)
	require.ErrorIs(t, err, domain.ErrPostActionInvalidRequest)

	err = repo.UpdateCompletedPostActions(ctx, &domain.PostActionDBUpdate{
		Key:              domain.HistoryKey{ContentType: domain.CategoryKino, ID: "id"},
		ExpectedRevision: "",
		NewRevision:      "rev-2",
	})
	require.ErrorIs(t, err, domain.ErrPostActionInvalidRequest)

	err = repo.UpdateCompletedPostActions(ctx, &domain.PostActionDBUpdate{
		Key:              domain.HistoryKey{ContentType: domain.CategoryKino, ID: "id"},
		ExpectedRevision: "rev-1",
		NewRevision:      "",
	})
	require.ErrorIs(t, err, domain.ErrPostActionInvalidRequest)

	// Неопубликованная запись.
	require.NoError(t, repo.SaveKino(ctx, testKinoRow("kino-unpub", "hash-unpub", "Unpub")))
	unpubKey := domain.HistoryKey{ContentType: domain.CategoryKino, ID: "kino-unpub"}
	_, err = repo.GetCompletedForPostActions(ctx, unpubKey)
	require.ErrorIs(t, err, domain.ErrHistoryNotFound)
	err = repo.UpdateCompletedPostActions(ctx, &domain.PostActionDBUpdate{
		Key:              unpubKey,
		ExpectedRevision: "rev-1",
		NewRevision:      "rev-2",
	})
	require.ErrorIs(t, err, domain.ErrHistoryNotFound)

	// Конфликт устаревшей ревизии не изменяет БД и external_files.
	row := testAnimeRow("anime-conflict", "hash-conflict", "Original", string(domain.StrategyRemux))
	require.NoError(t, repo.SaveAnime(ctx, row))
	fact := testHistoryFact("Original")
	fact.Summary.Strategy = domain.StrategyRemux
	stageID, err := repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{TorrentHash: row.TorrentHash, Fact: *fact})
	require.NoError(t, err)
	key, err := repo.PublishRemuxCompletion(ctx, stageID, domain.RemuxTagAssigned)
	require.NoError(t, err)
	require.NoError(t, repo.UpsertExternalArtifact(ctx, domain.ExternalArtifact{
		ContentType: domain.CategoryAnime,
		TorrentHash: row.TorrentHash,
		Kind:        domain.ArtifactRemuxEpisode,
		FilePath:    "/media/anime/Original/ep1.mkv",
	}))

	before, err := repo.GetCompletedForPostActions(ctx, key)
	require.NoError(t, err)

	err = repo.UpdateCompletedPostActions(ctx, &domain.PostActionDBUpdate{
		Key:                 key,
		ExpectedRevision:    "stale-revision",
		NewRevision:         "rev-should-not-apply",
		Title:               "Tampered",
		Season:              9,
		PosterURL:           "https://example.com/bad.jpg",
		Fact:                before.Completed.Fact,
		RemoveArtifactPaths: []string{"/media/anime/Original/ep1.mkv"},
		UpsertArtifacts: []domain.ExternalArtifact{{
			ContentType: domain.CategoryAnime,
			TorrentHash: row.TorrentHash,
			Kind:        domain.ArtifactPosterFile,
			FilePath:    "/media/anime/Original/poster.jpg",
		}},
	})
	require.ErrorIs(t, err, domain.ErrHistoryRevisionConflict)

	after, err := repo.GetCompletedForPostActions(ctx, key)
	require.NoError(t, err)
	require.Equal(t, before.Completed.Summary.Revision, after.Completed.Summary.Revision)
	require.Equal(t, "Original", after.Title)
	require.Equal(t, 1, after.Season)
	require.Equal(t, "", after.PosterURL)
	require.Equal(t, before.Completed.Artifacts, after.Completed.Artifacts)

	var epCount int
	require.NoError(t, repo.store.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM anime_remux_episodes WHERE torrent_hash = ?`, row.TorrentHash,
	).Scan(&epCount))
	require.Zero(t, epCount)
}

func TestListForeignExternalPaths(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	artifacts := []domain.ExternalArtifact{
		{ContentType: domain.CategoryAnime, TorrentHash: "hash-self", Kind: domain.ArtifactPosterFile, FilePath: "/media/anime/Show/poster.jpg"},
		{ContentType: domain.CategoryAnime, TorrentHash: "hash-other-anime", Kind: domain.ArtifactRemuxEpisode, FilePath: "/media/anime/Other/ep01.mkv"},
		{ContentType: domain.CategorySerial, TorrentHash: "hash-other-serial", Kind: domain.ArtifactNFOFile, FilePath: "/media/anime/Show/../Serial/ep01.nfo"},
		{ContentType: domain.CategoryKino, TorrentHash: "hash-other-prefix", Kind: domain.ArtifactPosterFile, FilePath: "/media/anime2/Movie/poster.jpg"},
		{ContentType: domain.CategoryKino, TorrentHash: "hash-other-root", Kind: domain.ArtifactPosterFile, FilePath: "/media/anime"},
		{ContentType: domain.CategoryKino, TorrentHash: "hash-other-rel", Kind: domain.ArtifactPosterFile, FilePath: "relative/poster.jpg"},
	}
	for i := range artifacts {
		require.NoError(t, repo.UpsertExternalArtifact(ctx, artifacts[i]))
	}

	allForeign, err := repo.ListForeignExternalPaths(ctx, "hash-self", "")
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"/media/anime/Other/ep01.mkv":          "hash-other-anime",
		"/media/anime/Show/../Serial/ep01.nfo": "hash-other-serial",
		"/media/anime2/Movie/poster.jpg":       "hash-other-prefix",
		"/media/anime":                         "hash-other-root",
		"relative/poster.jpg":                  "hash-other-rel",
	}, allForeign)

	scoped, err := repo.ListForeignExternalPaths(ctx, "hash-self", "/media/anime/")
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"/media/anime/Other/ep01.mkv":          "hash-other-anime",
		"/media/anime/Show/../Serial/ep01.nfo": "hash-other-serial",
	}, scoped)
}
