package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
)

func testHistoryFactAt(title string, completedAt time.Time) *domain.EnrichmentFact {
	fact := testHistoryFact(title)
	fact.CompletedAt = completedAt
	return fact
}

func saveCompletedRemux(
	t *testing.T,
	repo *Repository,
	row *domain.Anime,
	fact *domain.EnrichmentFact,
) domain.HistoryKey {
	t.Helper()
	ctx := t.Context()
	require.NoError(t, repo.SaveAnime(ctx, row))
	stageID, err := repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{
		TorrentHash: row.TorrentHash,
		Tag:         "zamazano",
		Fact:        *fact,
	})
	require.NoError(t, err)
	key, err := repo.PublishRemuxCompletion(ctx, stageID, domain.RemuxTagAssigned)
	require.NoError(t, err)
	return key
}

func TestRepositoryListCompletedForRevision(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	serialRow := testSerialRow("serial-1", "hash-serial-1", "Show")
	serialKey, err := repo.SaveCompletedSerial(ctx, serialRow, testHistoryFact("Show"))
	require.NoError(t, err)

	kinoRow := testKinoRow("kino-1", "hash-kino-1", "Film")
	kinoRow.Orphaned = true
	kinoKey, err := repo.SaveCompletedKino(ctx, kinoRow, testHistoryFact("Film"))
	require.NoError(t, err)

	flatRow := testAnimeRow("anime-flat", "hash-anime-flat", "Flat", string(domain.StrategyFlatRename))
	flatFact := testHistoryFact("Flat")
	flatFact.Summary.Strategy = domain.StrategyFlatRename
	flatKey, err := repo.SaveCompletedFlatRename(ctx, flatRow, flatFact, nil)
	require.NoError(t, err)

	remuxRow := testAnimeRow("anime-remux", "hash-anime-remux", "Remux", string(domain.StrategyRemux))
	remuxRow.Orphaned = true
	remuxFact := testHistoryFact("Remux")
	remuxFact.Summary.Strategy = domain.StrategyRemux
	remuxKey := saveCompletedRemux(t, repo, remuxRow, remuxFact)

	// Незавершённые, сбойные и подготовленные к финализации записи должны исключаться.
	unappliedSerial := testSerialRow("serial-unapplied", "hash-serial-unapplied", "Unapplied Show")
	require.NoError(t, repo.SaveSerial(ctx, unappliedSerial))

	appliedNoHistoryKino := testKinoRow("kino-no-hist", "hash-kino-no-hist", "Applied No History")
	appliedNoHistoryKino.Applied = true
	require.NoError(t, repo.SaveKino(ctx, appliedNoHistoryKino))

	processingAnime := testAnimeRow("anime-proc", "hash-anime-proc", "Processing", string(domain.StrategyFlatRename))
	processingAnime.ProcessingStatus = string(domain.StatusProcessing)
	require.NoError(t, repo.SaveAnime(ctx, processingAnime))

	failedAnime := testAnimeRow("anime-fail", "hash-anime-fail", "Failed", string(domain.StrategyRemux))
	failedAnime.ProcessingStatus = string(domain.StatusFailed)
	failedAnime.Applied = true
	require.NoError(t, repo.SaveAnime(ctx, failedAnime))

	stagedAnime := testAnimeRow("anime-staged", "hash-anime-staged", "Staged", string(domain.StrategyRemux))
	stagedAnime.ProcessingStatus = string(domain.StatusProcessing)
	require.NoError(t, repo.SaveAnime(ctx, stagedAnime))
	_, err = repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{
		TorrentHash: stagedAnime.TorrentHash,
		Tag:         "zamazano",
		Fact:        *testHistoryFact("Staged"),
	})
	require.NoError(t, err)

	targets, err := repo.ListCompletedForRevision(ctx)
	require.NoError(t, err)
	require.Equal(t, []domain.RevisionTarget{
		{Key: flatKey, TorrentHash: flatRow.TorrentHash, Orphaned: false},
		{Key: remuxKey, TorrentHash: remuxRow.TorrentHash, Orphaned: true},
		{Key: kinoKey, TorrentHash: kinoRow.TorrentHash, Orphaned: true},
		{Key: serialKey, TorrentHash: serialRow.TorrentHash, Orphaned: false},
	}, targets)
}

func TestRepositoryApplyOrphanStatusDiff(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	// Пустой diff — no-op.
	require.NoError(t, repo.ApplyOrphanStatusDiff(ctx, nil, nil))

	serialKey, err := repo.SaveCompletedSerial(ctx, testSerialRow("s-1", "h-s1", "Show"), testHistoryFact("Show"))
	require.NoError(t, err)

	kinoRow := testKinoRow("k-1", "h-k1", "Film")
	kinoRow.Orphaned = true
	kinoKey, err := repo.SaveCompletedKino(ctx, kinoRow, testHistoryFact("Film"))
	require.NoError(t, err)

	flatFact := testHistoryFact("Flat")
	flatFact.Summary.Strategy = domain.StrategyFlatRename
	flatKey, err := repo.SaveCompletedFlatRename(
		ctx,
		testAnimeRow("a-flat", "h-af", "Flat", string(domain.StrategyFlatRename)),
		flatFact,
		nil,
	)
	require.NoError(t, err)

	remuxRow := testAnimeRow("a-remux", "h-ar", "Remux", string(domain.StrategyRemux))
	remuxRow.Orphaned = true
	remuxFact := testHistoryFact("Remux")
	remuxFact.Summary.Strategy = domain.StrategyRemux
	remuxKey := saveCompletedRemux(t, repo, remuxRow, remuxFact)

	unappliedKino := testKinoRow("k-unapplied", "h-ku", "Unapplied")
	require.NoError(t, repo.SaveKino(ctx, unappliedKino))

	stagedAnime := testAnimeRow("a-staged", "h-as", "Staged", string(domain.StrategyRemux))
	stagedAnime.Orphaned = true
	require.NoError(t, repo.SaveAnime(ctx, stagedAnime))
	_, err = repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{
		TorrentHash: stagedAnime.TorrentHash,
		Fact:        *testHistoryFact("Staged"),
	})
	require.NoError(t, err)

	// Невалидный ключ отклоняется без частичного применения остальных обновлений.
	err = repo.ApplyOrphanStatusDiff(
		ctx,
		[]domain.HistoryKey{serialKey, {ContentType: domain.CategoryKino, ID: ""}},
		[]domain.HistoryKey{kinoKey},
	)
	require.ErrorIs(t, err, domain.ErrOrphanInvalidRequest)

	before, err := repo.ListCompletedForRevision(ctx)
	require.NoError(t, err)
	require.Equal(t, []domain.RevisionTarget{
		{Key: flatKey, TorrentHash: "h-af", Orphaned: false},
		{Key: remuxKey, TorrentHash: "h-ar", Orphaned: true},
		{Key: kinoKey, TorrentHash: "h-k1", Orphaned: true},
		{Key: serialKey, TorrentHash: "h-s1", Orphaned: false},
	}, before)

	// Атомарно помечаем и восстанавливаем; незавершённые записи не меняются.
	require.NoError(t, repo.ApplyOrphanStatusDiff(
		ctx,
		[]domain.HistoryKey{serialKey, flatKey, {ContentType: domain.CategoryKino, ID: unappliedKino.ID}},
		[]domain.HistoryKey{kinoKey, remuxKey, {ContentType: domain.CategoryAnime, ID: stagedAnime.ID}},
	))

	after, err := repo.ListCompletedForRevision(ctx)
	require.NoError(t, err)
	require.Equal(t, []domain.RevisionTarget{
		{Key: flatKey, TorrentHash: "h-af", Orphaned: true},
		{Key: remuxKey, TorrentHash: "h-ar", Orphaned: false},
		{Key: kinoKey, TorrentHash: "h-k1", Orphaned: false},
		{Key: serialKey, TorrentHash: "h-s1", Orphaned: true},
	}, after)

	gotUnapplied, err := repo.GetKinoByHash(ctx, unappliedKino.TorrentHash)
	require.NoError(t, err)
	require.False(t, gotUnapplied.Orphaned)

	gotStaged, err := repo.GetAnimeByHash(ctx, stagedAnime.TorrentHash)
	require.NoError(t, err)
	require.True(t, gotStaged.Orphaned)
}

func TestRepositoryListOrphanedCompleted(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	empty, err := repo.ListOrphanedCompleted(ctx)
	require.NoError(t, err)
	require.Empty(t, empty)

	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	// Активная (не потеряшка) запись — исключается.
	activeKino := testKinoRow("kino-active", "hash-kino-active", "Active Film")
	_, err = repo.SaveCompletedKino(ctx, activeKino, testHistoryFactAt("Active Film", t2.Add(time.Hour)))
	require.NoError(t, err)

	// Незавершённая запись с orphaned = 1 — исключается.
	incompleteSerial := testSerialRow("serial-inc", "hash-serial-inc", "Incomplete")
	incompleteSerial.Orphaned = true
	require.NoError(t, repo.SaveSerial(ctx, incompleteSerial))

	// Потеряшки с одинаковым CompletedAt (t2) для проверки порядка ContentType ASC, ID ASC.
	serialRow := testSerialRow("serial-1", "hash-serial-1", "Show")
	serialRow.Orphaned = true
	serialKey, err := repo.SaveCompletedSerial(ctx, serialRow, testHistoryFactAt("Show", t2))
	require.NoError(t, err)

	kinoRow := testKinoRow("kino-1", "hash-kino-1", "Film")
	kinoRow.Orphaned = true
	kinoKey, err := repo.SaveCompletedKino(ctx, kinoRow, testHistoryFactAt("Film", t2))
	require.NoError(t, err)

	flatRow := testAnimeRow("anime-b", "hash-anime-b", "Flat", string(domain.StrategyFlatRename))
	flatRow.Orphaned = true
	flatFact := testHistoryFactAt("Flat", t2)
	flatFact.Summary.Strategy = ""
	flatKey, err := repo.SaveCompletedFlatRename(ctx, flatRow, flatFact, []domain.ExternalArtifact{{
		ContentType: domain.CategoryAnime,
		TorrentHash: flatRow.TorrentHash,
		Kind:        domain.ArtifactIgnoreFile,
		FilePath:    "/downloads/Flat/.ignore",
		Identity:    domain.FileIdentity{DeviceID: 1, Inode: 2, Size: 3, ModTimeUnixNano: 4},
	}})
	require.NoError(t, err)

	// Более ранняя потеряшка (t1) — должна идти последней.
	remuxRow := testAnimeRow("anime-a", "hash-anime-a", "Remux", string(domain.StrategyRemux))
	remuxRow.Orphaned = true
	remuxFact := testHistoryFactAt("Remux", t1)
	remuxFact.Summary.Strategy = domain.StrategyRemux
	remuxFact.Files = []domain.HistoryFactFile{{
		Kind:     domain.ArtifactRemuxEpisode,
		Path:     "/media/Remux/Remux - S01E01.mkv",
		Identity: domain.FileIdentity{DeviceID: 5, Inode: 6, Size: 7, ModTimeUnixNano: 8},
	}}
	remuxKey := saveCompletedRemux(t, repo, remuxRow, remuxFact)

	items, err := repo.ListOrphanedCompleted(ctx)
	require.NoError(t, err)
	require.Len(t, items, 4)

	require.Equal(t, flatKey, items[0].Summary.Key)
	require.Equal(t, domain.StrategyFlatRename, items[0].Summary.Strategy)
	require.Len(t, items[0].Artifacts, 1)
	require.Equal(t, domain.ArtifactIgnoreFile, items[0].Artifacts[0].Kind)

	require.Equal(t, kinoKey, items[1].Summary.Key)
	require.Len(t, items[1].Artifacts, 1)
	require.Equal(t, domain.ArtifactNFOFile, items[1].Artifacts[0].Kind)

	require.Equal(t, serialKey, items[2].Summary.Key)
	require.Len(t, items[2].Artifacts, 1)
	require.Equal(t, domain.ArtifactNFOFile, items[2].Artifacts[0].Kind)

	require.Equal(t, remuxKey, items[3].Summary.Key)
	require.Equal(t, domain.StrategyRemux, items[3].Summary.Strategy)
	require.Len(t, items[3].Artifacts, 1)
	require.Equal(t, domain.ArtifactRemuxEpisode, items[3].Artifacts[0].Kind)
	require.Equal(t, domain.FileIdentity{DeviceID: 5, Inode: 6, Size: 7, ModTimeUnixNano: 8}, items[3].Artifacts[0].Identity)
}

func TestRepositoryGetOrphanedCompleted(t *testing.T) {
	repo := openTestRepository(t)
	ctx := t.Context()

	_, err := repo.GetOrphanedCompleted(ctx, domain.HistoryKey{ContentType: domain.CategoryKino, ID: ""})
	require.ErrorIs(t, err, domain.ErrOrphanInvalidRequest)

	_, err = repo.GetOrphanedCompleted(ctx, domain.HistoryKey{ContentType: "unknown", ID: "id-1"})
	require.ErrorIs(t, err, domain.ErrOrphanInvalidRequest)

	_, err = repo.GetOrphanedCompleted(ctx, domain.HistoryKey{ContentType: domain.CategoryKino, ID: "missing"})
	require.ErrorIs(t, err, domain.ErrOrphanNotFound)

	// Незавершённая запись (даже с orphaned = 1) -> ErrOrphanNotFound.
	incomplete := testSerialRow("serial-inc", "hash-serial-inc", "Incomplete")
	incomplete.Orphaned = true
	require.NoError(t, repo.SaveSerial(ctx, incomplete))
	_, err = repo.GetOrphanedCompleted(ctx, domain.HistoryKey{ContentType: domain.CategorySerial, ID: incomplete.ID})
	require.ErrorIs(t, err, domain.ErrOrphanNotFound)

	// Завершённая, но не orphaned -> ErrOrphanNotOrphaned.
	activeKey, err := repo.SaveCompletedKino(ctx, testKinoRow("kino-active", "hash-active", "Active"), testHistoryFact("Active"))
	require.NoError(t, err)
	_, err = repo.GetOrphanedCompleted(ctx, activeKey)
	require.ErrorIs(t, err, domain.ErrOrphanNotOrphaned)

	// Anime с remux_finalization_json IS NOT NULL -> ErrOrphanNotFound.
	staged := testAnimeRow("anime-staged", "hash-staged", "Staged", string(domain.StrategyRemux))
	staged.Orphaned = true
	require.NoError(t, repo.SaveAnime(ctx, staged))
	_, err = repo.StageRemuxCompletion(ctx, &domain.RemuxCompletion{
		TorrentHash: staged.TorrentHash,
		Fact:        *testHistoryFact("Staged"),
	})
	require.NoError(t, err)
	_, err = repo.GetOrphanedCompleted(ctx, domain.HistoryKey{ContentType: domain.CategoryAnime, ID: staged.ID})
	require.ErrorIs(t, err, domain.ErrOrphanNotFound)

	// Завершённый orphaned anime возвращается с артефактами и стратегией.
	orphanedAnime := testAnimeRow("anime-orp", "hash-orp", "Orphaned Anime", string(domain.StrategyFlatRename))
	orphanedAnime.Orphaned = true
	fact := testHistoryFact("Orphaned Anime")
	fact.Summary.Strategy = ""
	orphanedKey, err := repo.SaveCompletedFlatRename(ctx, orphanedAnime, fact, []domain.ExternalArtifact{{
		ContentType: domain.CategoryAnime,
		TorrentHash: orphanedAnime.TorrentHash,
		Kind:        domain.ArtifactPosterFile,
		FilePath:    "/media/Orphaned Anime/poster.jpg",
		Identity:    domain.FileIdentity{DeviceID: 9, Inode: 10, Size: 11, ModTimeUnixNano: 12},
	}})
	require.NoError(t, err)

	got, err := repo.GetOrphanedCompleted(ctx, orphanedKey)
	require.NoError(t, err)
	require.Equal(t, orphanedKey, got.Summary.Key)
	require.Equal(t, domain.StrategyFlatRename, got.Summary.Strategy)
	require.Len(t, got.Artifacts, 1)
	require.Equal(t, domain.ArtifactPosterFile, got.Artifacts[0].Kind)
	require.Equal(t, "/media/Orphaned Anime/poster.jpg", got.Artifacts[0].FilePath)
}
