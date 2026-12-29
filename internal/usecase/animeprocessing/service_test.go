package animeprocessing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"zamazka/internal/domain"
	"zamazka/internal/mediaparse"
)

type renameCall struct {
	hash    string
	oldPath string
	newPath string
}

type categoryCall struct {
	hash     string
	category string
}

type fakeTorrentClient struct {
	mu               sync.Mutex
	downloads        []TorrentDownload // последовательные ответы GetDownload (при len > 1 сдвигается)
	getDownloadErr   error
	categorySavePath map[string]string
	categoryErr      error
	renameErrAt      int // 1-based индекс вызова RenameFile, на котором вернуть ошибку
	renameErr        error
	setCategoryErr   error
	tagErr           error

	calls       []string
	renames     []renameCall
	categories  []categoryCall
	tagCalls    []string
	downloadIdx int
}

func (f *fakeTorrentClient) GetDownload(_ context.Context, hash string) (TorrentDownload, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "GetDownload:"+hash)
	if f.getDownloadErr != nil {
		return TorrentDownload{}, f.getDownloadErr
	}
	if len(f.downloads) == 0 {
		return TorrentDownload{}, domain.ErrAnimeProcDownloadNotFound
	}
	idx := f.downloadIdx
	if idx >= len(f.downloads) {
		idx = len(f.downloads) - 1
	} else {
		f.downloadIdx++
	}
	return f.downloads[idx], nil
}

func (f *fakeTorrentClient) GetCategorySavePath(_ context.Context, category string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "GetCategorySavePath:"+category)
	if f.categoryErr != nil {
		return "", f.categoryErr
	}
	path, ok := f.categorySavePath[category]
	if !ok || strings.TrimSpace(path) == "" {
		return "", domain.ErrAnimeProcTargetCategoryNotSet
	}
	return path, nil
}

func (f *fakeTorrentClient) RenameFile(_ context.Context, hash, oldPath, newPath string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "RenameFile:"+oldPath+"->"+newPath)
	f.renames = append(f.renames, renameCall{hash: hash, oldPath: oldPath, newPath: newPath})
	if f.renameErr != nil && (f.renameErrAt == 0 || len(f.renames) == f.renameErrAt) {
		return f.renameErr
	}
	return nil
}

func (f *fakeTorrentClient) SetCategory(_ context.Context, hash, category string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "SetCategory:"+category)
	f.categories = append(f.categories, categoryCall{hash: hash, category: category})
	if f.setCategoryErr != nil {
		return f.setCategoryErr
	}
	return nil
}

func (f *fakeTorrentClient) EnsureTagAndAssign(_ context.Context, hash, tag string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "EnsureTagAndAssign:"+hash+":"+tag)
	f.tagCalls = append(f.tagCalls, tag)
	return f.tagErr
}

func (f *fakeTorrentClient) getTagCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.tagCalls...)
}

func (f *fakeTorrentClient) getRenames() []renameCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]renameCall(nil), f.renames...)
}

func (f *fakeTorrentClient) getCategories() []categoryCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]categoryCall(nil), f.categories...)
}

type statusUpdateCall struct {
	hash    string
	status  string
	errText string
	applied bool
}

type fakeScopeCapturer struct {
	identities map[string]domain.FileIdentity
	err        error
}

func (f *fakeScopeCapturer) Capture(_ context.Context, scope *domain.HistoryScope) (domain.HistoryPathEvidenceSet, error) {
	if f.err != nil {
		return domain.HistoryPathEvidenceSet{}, f.err
	}
	items := make([]domain.HistoryPathEvidence, 0, len(scope.Paths))
	for i := range scope.Paths {
		p := scope.Paths[i]
		id, ok := f.identities[p.Path]
		if !ok {
			items = append(items, domain.HistoryPathEvidence{
				Path:  p.Path,
				Kind:  p.Kind,
				State: domain.HistoryPathAbsent,
			})
			continue
		}
		items = append(items, domain.HistoryPathEvidence{
			Path:     p.Path,
			Kind:     p.Kind,
			State:    domain.HistoryPathPresent,
			Identity: id,
		})
	}
	return domain.HistoryPathEvidenceSet{Root: scope.Root, Items: items}, nil
}

type fakeHistoryStore struct {
	mu                 sync.Mutex
	anime              *domain.Anime
	animeByHash        map[string]*domain.Anime
	completedHashes    map[string]bool
	getAnimeErr        error
	saveErr            error
	updateStatusErr    error
	deleteRemuxErr     error
	upsertArtErr       error
	replaceArtErr      error
	recoverCount       int64
	recoverErr         error
	saveCompletedErr   error
	replaceFlatErr     error
	replaceFlatCalls   int
	lastReplaceTarget  *domain.HistoryReplaceTarget
	replaceSuperseded  []domain.HistoryScope
	returnedFlatID     string
	checkpoint         *domain.AnimeRemuxCheckpoint
	calls              []string
	savedAnime         []*domain.Anime
	savedFlatFacts     []*domain.EnrichmentFact
	savedFlatArtifacts [][]domain.ExternalArtifact
	statusUpdates      []statusUpdateCall
	upsertedEpisodes   []domain.AnimeCompletedEpisodeRecord
	upsertedArts       []domain.ExternalArtifact
	deletedRemuxHash   []string
	replacedArts       []domain.ExternalArtifact
	replacedType       domain.DownloadCategory
	replacedHash       string
	artifactsByHash    map[string][]domain.ExternalArtifact
	foreignOwners      map[string]string
	listOwnErr         error
	listOwnersErr      error

	stageErr     error
	publishErr   error
	resetErr     error
	resetOutcome domain.RemuxResetOutcome
	getStageErr  error
	listStageErr error
	staged       *domain.RemuxCompletion
	stagedCalls  []*domain.RemuxCompletion
	publishCalls []publishRemuxCall
	resetCalls   []domain.RemuxFinalizationID
	publishedKey domain.HistoryKey
	onStage      func()
}

type publishRemuxCall struct {
	id  domain.RemuxFinalizationID
	tag domain.RemuxTagOutcome
}

func (f *fakeHistoryStore) SaveCompletedFlatRename(
	_ context.Context,
	row *domain.Anime,
	fact *domain.EnrichmentFact,
	artifacts []domain.ExternalArtifact,
) (domain.HistoryKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "SaveCompletedFlatRename:"+row.TorrentHash)
	if f.saveCompletedErr != nil {
		return domain.HistoryKey{}, f.saveCompletedErr
	}
	copied := *row
	copied.VoiceGroups = append([]string(nil), row.VoiceGroups...)
	copied.SubtitleGroups = append([]string(nil), row.SubtitleGroups...)
	copied.DetectedParts = append([]string(nil), row.DetectedParts...)
	f.savedAnime = append(f.savedAnime, &copied)
	f.anime = &copied
	if fact != nil {
		fcp := *fact
		f.savedFlatFacts = append(f.savedFlatFacts, &fcp)
	}
	artCopy := append([]domain.ExternalArtifact(nil), artifacts...)
	f.savedFlatArtifacts = append(f.savedFlatArtifacts, artCopy)
	f.replacedType = domain.CategoryAnime
	f.replacedHash = row.TorrentHash
	f.replacedArts = artCopy
	f.deletedRemuxHash = append(f.deletedRemuxHash, row.TorrentHash)
	if f.checkpoint != nil && f.checkpoint.TorrentHash == row.TorrentHash {
		f.checkpoint.CompletedEpisodes = nil
	}
	id := copied.ID
	if f.returnedFlatID != "" {
		id = f.returnedFlatID
	}
	return domain.HistoryKey{ContentType: domain.CategoryAnime, ID: id}, nil
}

func (f *fakeHistoryStore) IsCompletedHash(_ context.Context, hash string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.completedHashes[hash], nil
}

func (f *fakeHistoryStore) ReplaceCompletedFlatRenameHash(
	_ context.Context,
	target *domain.HistoryReplaceTarget,
	row *domain.Anime,
	fact *domain.EnrichmentFact,
	artifacts []domain.ExternalArtifact,
) (domain.HistoryKey, []domain.HistoryScope, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "ReplaceCompletedFlatRenameHash:"+row.TorrentHash)
	f.replaceFlatCalls++
	f.lastReplaceTarget = target
	if f.replaceFlatErr != nil {
		return domain.HistoryKey{}, nil, f.replaceFlatErr
	}
	copied := *row
	f.savedAnime = append(f.savedAnime, &copied)
	f.anime = &copied
	if fact != nil {
		fcp := *fact
		f.savedFlatFacts = append(f.savedFlatFacts, &fcp)
	}
	f.savedFlatArtifacts = append(f.savedFlatArtifacts, append([]domain.ExternalArtifact(nil), artifacts...))
	return target.Key, append([]domain.HistoryScope(nil), f.replaceSuperseded...), nil
}

func (f *fakeHistoryStore) GetAnimeByHash(_ context.Context, hash string) (*domain.Anime, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "GetAnimeByHash:"+hash)
	if f.getAnimeErr != nil {
		return nil, f.getAnimeErr
	}
	if f.animeByHash != nil {
		if row, ok := f.animeByHash[hash]; ok {
			return row, nil
		}
	}
	return f.anime, nil
}

func (f *fakeHistoryStore) SaveAnime(_ context.Context, anime *domain.Anime) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "SaveAnime:"+anime.TorrentHash)
	if f.saveErr != nil {
		return f.saveErr
	}
	copied := *anime
	copied.VoiceGroups = append([]string(nil), anime.VoiceGroups...)
	copied.SubtitleGroups = append([]string(nil), anime.SubtitleGroups...)
	copied.DetectedParts = append([]string(nil), anime.DetectedParts...)
	f.savedAnime = append(f.savedAnime, &copied)
	f.anime = &copied
	if copied.Strategy == string(domain.StrategyRemux) {
		var existingEps []domain.AnimeCompletedEpisodeRecord
		if f.checkpoint != nil && f.checkpoint.TorrentHash == copied.TorrentHash {
			existingEps = append([]domain.AnimeCompletedEpisodeRecord(nil), f.checkpoint.CompletedEpisodes...)
		}
		f.checkpoint = &domain.AnimeRemuxCheckpoint{
			TorrentHash:       copied.TorrentHash,
			ProcessingStatus:  domain.AnimeProcessingStatus(copied.ProcessingStatus),
			TargetPath:        copied.TargetPath,
			CompletedEpisodes: existingEps,
		}
	}
	return nil
}

func (f *fakeHistoryStore) UpdateAnimeProcessingStatus(ctx context.Context, hash, status, errText string, applied bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "UpdateAnimeProcessingStatus:"+hash+":"+status)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if f.updateStatusErr != nil {
		return f.updateStatusErr
	}
	f.statusUpdates = append(f.statusUpdates, statusUpdateCall{
		hash:    hash,
		status:  status,
		errText: errText,
		applied: applied,
	})
	if f.anime != nil && f.anime.TorrentHash == hash {
		f.anime.ProcessingStatus = status
		f.anime.ProcessingError = errText
		f.anime.Applied = applied
	}
	if f.checkpoint != nil && f.checkpoint.TorrentHash == hash {
		f.checkpoint.ProcessingStatus = domain.AnimeProcessingStatus(status)
	}
	return nil
}

func (f *fakeHistoryStore) GetIncompleteRemux(_ context.Context, hash string) (*domain.AnimeRemuxCheckpoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "GetIncompleteRemux:"+hash)
	return f.checkpoint, nil
}

//nolint:gocritic // hugeParam: тестовый двойник повторяет контракт HistoryStore
func (f *fakeHistoryStore) UpsertRemuxEpisode(_ context.Context, hash string, rec domain.AnimeCompletedEpisodeRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "UpsertRemuxEpisode:"+hash)
	copied := rec
	copied.AudioPaths = append([]string(nil), rec.AudioPaths...)
	copied.SubtitlePaths = append([]string(nil), rec.SubtitlePaths...)
	copied.FontPaths = append([]string(nil), rec.FontPaths...)
	f.upsertedEpisodes = append(f.upsertedEpisodes, copied)
	if f.checkpoint == nil {
		f.checkpoint = &domain.AnimeRemuxCheckpoint{TorrentHash: hash}
	}
	replaced := false
	for i := range f.checkpoint.CompletedEpisodes {
		if f.checkpoint.CompletedEpisodes[i].EpisodeNumber == copied.EpisodeNumber {
			f.checkpoint.CompletedEpisodes[i] = copied
			replaced = true
			break
		}
	}
	if !replaced {
		f.checkpoint.CompletedEpisodes = append(f.checkpoint.CompletedEpisodes, copied)
	}
	return nil
}

func (f *fakeHistoryStore) DeleteRemuxEpisodes(_ context.Context, hash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "DeleteRemuxEpisodes:"+hash)
	if f.deleteRemuxErr != nil {
		return f.deleteRemuxErr
	}
	f.deletedRemuxHash = append(f.deletedRemuxHash, hash)
	return nil
}

//nolint:gocritic // hugeParam: тестовый двойник повторяет контракт HistoryStore
func (f *fakeHistoryStore) UpsertExternalArtifact(_ context.Context, artifact domain.ExternalArtifact) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "UpsertExternalArtifact:"+artifact.FilePath)
	if f.upsertArtErr != nil {
		return f.upsertArtErr
	}
	f.upsertedArts = append(f.upsertedArts, artifact)
	if f.artifactsByHash == nil {
		f.artifactsByHash = make(map[string][]domain.ExternalArtifact)
	}
	list := f.artifactsByHash[artifact.TorrentHash]
	updated := false
	for i := range list {
		if list[i].ContentType == artifact.ContentType && list[i].FilePath == artifact.FilePath {
			list[i] = artifact
			updated = true
			break
		}
	}
	if !updated {
		list = append(list, artifact)
	}
	f.artifactsByHash[artifact.TorrentHash] = list
	return nil
}

func (f *fakeHistoryStore) ReplaceExternalArtifacts(_ context.Context, contentType domain.DownloadCategory, hash string, artifacts []domain.ExternalArtifact) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "ReplaceExternalArtifacts:"+hash)
	if f.replaceArtErr != nil {
		return f.replaceArtErr
	}
	f.replacedType = contentType
	f.replacedHash = hash
	f.replacedArts = append([]domain.ExternalArtifact(nil), artifacts...)
	if f.artifactsByHash == nil {
		f.artifactsByHash = make(map[string][]domain.ExternalArtifact)
	}
	f.artifactsByHash[hash] = append([]domain.ExternalArtifact(nil), artifacts...)
	return nil
}

func (f *fakeHistoryStore) ListExternalArtifacts(_ context.Context, contentType domain.DownloadCategory, hash string) ([]domain.ExternalArtifact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "ListExternalArtifacts:"+hash)
	if f.listOwnErr != nil {
		return nil, f.listOwnErr
	}
	var out []domain.ExternalArtifact
	for _, art := range f.artifactsByHash[hash] {
		if art.ContentType == contentType {
			out = append(out, art)
		}
	}
	return out, nil
}

func (f *fakeHistoryStore) ListAnimeTargetPathOwners(_ context.Context, excludeHash string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "ListAnimeTargetPathOwners:"+excludeHash)
	if f.listOwnersErr != nil {
		return nil, f.listOwnersErr
	}
	owners := make(map[string]string)
	for path, owner := range f.foreignOwners {
		if owner != "" && owner != excludeHash {
			owners[path] = owner
		}
	}
	for ownerHash, arts := range f.artifactsByHash {
		if ownerHash == "" || ownerHash == excludeHash {
			continue
		}
		for i := range arts {
			if arts[i].ContentType == domain.CategoryAnime && arts[i].FilePath != "" {
				owners[arts[i].FilePath] = ownerHash
			}
		}
	}
	return owners, nil
}

func (f *fakeHistoryStore) RecoverStaleAnimeProcessing(_ context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "RecoverStaleAnimeProcessing")
	if f.recoverErr != nil {
		return 0, f.recoverErr
	}
	var count int64
	if f.anime != nil && f.anime.ProcessingStatus == string(domain.StatusProcessing) {
		f.anime.ProcessingStatus = string(domain.StatusFailed)
		if f.anime.ProcessingError == "" {
			f.anime.ProcessingError = "processing interrupted before completion"
		}
		f.anime.Applied = false
		if f.checkpoint != nil && f.checkpoint.TorrentHash == f.anime.TorrentHash {
			f.checkpoint.ProcessingStatus = domain.StatusFailed
		}
		count++
	}
	if f.recoverCount > 0 {
		return f.recoverCount, nil
	}
	return count, nil
}

func (f *fakeHistoryStore) StageRemuxCompletion(_ context.Context, completion *domain.RemuxCompletion) (domain.RemuxFinalizationID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "StageRemuxCompletion:"+completion.TorrentHash)
	if f.onStage != nil {
		f.onStage()
	}
	if f.stageErr != nil {
		return "", f.stageErr
	}
	cp := *completion
	if cp.ID.Empty() {
		cp.ID = domain.RemuxFinalizationID(newUUIDv7())
	}
	f.staged = &cp
	f.stagedCalls = append(f.stagedCalls, &cp)
	if f.anime != nil && f.anime.TorrentHash == cp.TorrentHash {
		f.anime.Applied = false
	}
	replaced := make([]domain.ExternalArtifact, 0, len(cp.Fact.Files))
	for i := range cp.Fact.Files {
		file := &cp.Fact.Files[i]
		replaced = append(replaced, domain.ExternalArtifact{
			ContentType: domain.CategoryAnime,
			TorrentHash: cp.TorrentHash,
			Kind:        file.Kind,
			FilePath:    file.Path,
			SourcePath:  file.SourcePath,
			Identity:    file.Identity,
		})
	}
	f.replacedType = domain.CategoryAnime
	f.replacedHash = cp.TorrentHash
	f.replacedArts = replaced
	return cp.ID, nil
}

func (f *fakeHistoryStore) PublishRemuxCompletion(_ context.Context, id domain.RemuxFinalizationID, tag domain.RemuxTagOutcome) (domain.HistoryKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "PublishRemuxCompletion:"+string(id)+":"+string(tag))
	f.publishCalls = append(f.publishCalls, publishRemuxCall{id: id, tag: tag})
	if f.publishErr != nil {
		return domain.HistoryKey{}, f.publishErr
	}
	if f.staged == nil || f.staged.ID != id {
		return domain.HistoryKey{}, domain.ErrHistoryRemuxStageConflict
	}
	f.staged = nil
	if f.anime != nil {
		f.anime.Applied = true
		f.anime.ProcessingStatus = string(domain.StatusCompleted)
		switch tag {
		case domain.RemuxTagNotAssigned:
			f.anime.ProcessingError = "remux tag was not assigned in qbittorrent"
		case domain.RemuxTagUnknown:
			f.anime.ProcessingError = "remux tag assignment outcome is unknown"
		default:
			f.anime.ProcessingError = ""
		}
	}
	if f.publishedKey.Valid() {
		return f.publishedKey, nil
	}
	rowID := "published-id"
	if f.anime != nil && f.anime.ID != "" {
		rowID = f.anime.ID
	}
	return domain.HistoryKey{ContentType: domain.CategoryAnime, ID: rowID}, nil
}

func (f *fakeHistoryStore) ResetRemuxCompletion(_ context.Context, id domain.RemuxFinalizationID) (domain.RemuxResetResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "ResetRemuxCompletion:"+string(id))
	f.resetCalls = append(f.resetCalls, id)
	if f.resetErr != nil {
		return domain.RemuxResetResult{ID: id}, f.resetErr
	}
	if f.resetOutcome != "" {
		if f.resetOutcome == domain.RemuxResetCompleted {
			f.staged = nil
			if f.anime != nil {
				f.anime.ProcessingStatus = string(domain.StatusFailed)
				f.anime.Applied = false
			}
		}
		return domain.RemuxResetResult{ID: id, Outcome: f.resetOutcome}, nil
	}
	if f.staged == nil || f.staged.ID != id {
		return domain.RemuxResetResult{ID: id, Outcome: domain.RemuxResetMissing}, nil
	}
	f.staged = nil
	if f.anime != nil {
		f.anime.ProcessingStatus = string(domain.StatusFailed)
		f.anime.Applied = false
	}
	return domain.RemuxResetResult{ID: id, Outcome: domain.RemuxResetCompleted}, nil
}

func (f *fakeHistoryStore) GetRemuxFinalization(_ context.Context, hash string) (*domain.RemuxCompletion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "GetRemuxFinalization:"+hash)
	if f.getStageErr != nil {
		return nil, f.getStageErr
	}
	if f.staged == nil || f.staged.TorrentHash != hash {
		return nil, nil
	}
	cp := *f.staged
	return &cp, nil
}

func (f *fakeHistoryStore) ListRemuxFinalizations(_ context.Context) ([]domain.RemuxCompletion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, "ListRemuxFinalizations")
	if f.listStageErr != nil {
		return nil, f.listStageErr
	}
	if f.staged == nil {
		return nil, nil
	}
	return []domain.RemuxCompletion{*f.staged}, nil
}

func (f *fakeHistoryStore) snapshot() (calls []string, saved []*domain.Anime, updates []statusUpdateCall, eps []domain.AnimeCompletedEpisodeRecord, replaced []domain.ExternalArtifact) {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls = append([]string(nil), f.calls...)
	for _, a := range f.savedAnime {
		cp := *a
		saved = append(saved, &cp)
	}
	updates = append([]statusUpdateCall(nil), f.statusUpdates...)
	eps = append([]domain.AnimeCompletedEpisodeRecord(nil), f.upsertedEpisodes...)
	replaced = append([]domain.ExternalArtifact(nil), f.replacedArts...)
	return calls, saved, updates, eps, replaced
}

type fakeRemuxRunner struct {
	mu                sync.Mutex
	checkAvailableErr error
	checkCalled       bool
	inputs            []RemuxEpisodeInput
	remuxFn           func(ctx context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error)
}

func (f *fakeRemuxRunner) CheckAvailable() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checkCalled = true
	return f.checkAvailableErr
}

//nolint:gocritic // hugeParam: тестовый двойник повторяет контракт RemuxRunner
func (f *fakeRemuxRunner) RemuxEpisode(ctx context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
	f.mu.Lock()
	copied := in
	copied.Tracks = append([]domain.AnimeEpisodeTrackPlan(nil), in.Tracks...)
	copied.FontPaths = append([]string(nil), in.FontPaths...)
	f.inputs = append(f.inputs, copied)
	fn := f.remuxFn
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, in)
	}
	return RemuxEpisodeOutput{
		FinalPath: filepath.Join(in.TargetDir, in.TargetName),
		FileSize:  128,
	}, nil
}

func (f *fakeRemuxRunner) snapshot() (checkCalled bool, inputs []RemuxEpisodeInput) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checkCalled, append([]RemuxEpisodeInput(nil), f.inputs...)
}

type artifactCheckCall struct {
	path         string
	expectedSize int64
}

type fakeArtifactChecker struct {
	mu       sync.Mutex
	dirErr   error
	statuses map[string]domain.RemuxFileStatus
	err      error
	checkFn  func(ctx context.Context, path string, expectedSize int64) (domain.RemuxFileStatus, error)
	calls    []artifactCheckCall
}

func (f *fakeArtifactChecker) CheckDir(_ context.Context, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dirErr
}

func (f *fakeArtifactChecker) CheckMKV(ctx context.Context, path string, expectedSize int64) (domain.RemuxFileStatus, error) {
	f.mu.Lock()
	f.calls = append(f.calls, artifactCheckCall{path: path, expectedSize: expectedSize})
	fn := f.checkFn
	statusMap := f.statuses
	err := f.err
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, path, expectedSize)
	}
	if err != nil {
		return "", err
	}
	if status, ok := statusMap[filepath.Clean(path)]; ok {
		return status, nil
	}
	return domain.RemuxFileMissing, nil
}

func (f *fakeArtifactChecker) snapshotCalls() []artifactCheckCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]artifactCheckCall(nil), f.calls...)
}

type fakeDiskSpaceChecker struct {
	mu        sync.Mutex
	err       error
	called    bool
	targetDir string
	reqBytes  uint64
	reqInodes uint64
}

func (f *fakeDiskSpaceChecker) CheckTargetSpace(_ context.Context, targetDir string, requiredBytes, requiredInodes uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.called = true
	f.targetDir = targetDir
	f.reqBytes = requiredBytes
	f.reqInodes = requiredInodes
	return f.err
}

func (f *fakeDiskSpaceChecker) snapshot() (called bool, targetDir string, reqBytes, reqInodes uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.called, f.targetDir, f.reqBytes, f.reqInodes
}

//nolint:gocritic // hugeParam: тестовый помощник повторяет контракт конструктора сервиса
func newTestService(torrents TorrentClient, history HistoryStore, opts Options) *Service {
	svc := NewService(
		context.Background(),
		torrents,
		history,
		&fakeRemuxRunner{},
		&fakeArtifactChecker{},
		&fakeDiskSpaceChecker{},
		opts,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	svc.moveWaitTimeout = 80 * time.Millisecond
	svc.movePollInterval = 5 * time.Millisecond
	return svc
}

func sampleFlatPlan() domain.AnimeEnrichmentPlan {
	return domain.AnimeEnrichmentPlan{
		TorrentHash:            "h-frieren",
		Title:                  "Frieren",
		SeasonCode:             "S01",
		DefaultStrategy:        domain.StrategyFlatRename,
		MatchedPattern:         "%* S%s ep.%e%*",
		PosterFile:             "Frieren TV-1/a/poster.jpg",
		ExtraFiles:             []string{"Frieren TV-1/OP/intro.mkv", "Frieren TV-1/ED/intro.mkv"},
		FontFiles:              []string{"Frieren TV-1/Fonts/font1.ttf", "Frieren TV-1/Fonts/sub/font2.otf"},
		SelectedVoiceGroups:    []string{"anilibria"},
		SelectedSubtitleGroups: []string{"Crunchyroll"},
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber:   0,
				EpisodeCode:     "E00",
				VideoSourcePath: "Frieren TV-1/Specials/Frieren SP00.mkv",
				BaseTargetName:  "Frieren - S01E00",
				RemuxTargetName: "Frieren - S01E00.mkv",
				FlatVideoTarget: "Frieren - S01E00.mkv",
			},
			{
				EpisodeNumber:   1,
				EpisodeCode:     "E01",
				VideoSourcePath: "Frieren TV-1/Frieren S1 ep.01.mkv",
				BaseTargetName:  "Frieren - S01E01",
				RemuxTargetName: "Frieren - S01E01.mkv",
				FlatVideoTarget: "Frieren - S01E01.mkv",
				Tracks: []domain.AnimeEpisodeTrackPlan{
					{
						Kind:           domain.AnimeTrackKindAudio,
						Group:          "anilibria",
						Language:       "ru",
						SourcePath:     "Frieren TV-1/RUS Sound/[anilibria]/ep01.mka",
						FlatTargetName: "Frieren - S01E01.ru.anilibria.mka",
					},
					{
						Kind:           domain.AnimeTrackKindSubtitles,
						Group:          "Crunchyroll",
						Language:       "ru",
						SourcePath:     "Frieren TV-1/RUS Subs/[Crunchyroll]/ep01_full.ass",
						FlatTargetName: "Frieren - S01E01.ru.Crunchyroll.ass",
					},
					{
						Kind:           domain.AnimeTrackKindSubtitles,
						Group:          "Crunchyroll",
						Language:       "ru",
						SourcePath:     "Frieren TV-1/RUS Subs/[Crunchyroll]/ep01_signs.ass",
						FlatTargetName: "Frieren - S01E01.ru.Crunchyroll.ass",
					},
				},
			},
		},
		SkippedFiles: []string{
			"Frieren TV-1/RUS Sound/[SHIZA]/ep01.mka",
			"Frieren TV-1/Frieren S1 ep.01 (10bit).mkv",
			"Frieren TV-1/Extras/rejected_trailer.mkv",
		},
	}
}

func TestPathsHelpers(t *testing.T) {
	t.Parallel()

	require.Equal(t, "Fate stay night", domain.SanitizePathComponent("Fate/stay\\night"))
	require.Equal(t, "Title Test", domain.SanitizePathComponent("Title: *?\"<>| Test.. "))
	require.Equal(t, "", domain.SanitizePathComponent(".."))
	require.Equal(t, "", domain.SanitizePathComponent("/\\"))

	require.Equal(t, "Season 01", domain.AnimeSeasonFolderName("S01"))
	require.Equal(t, "Season 12", domain.AnimeSeasonFolderName("S12"))
	require.Equal(t, "Season 00", domain.AnimeSeasonFolderName("S00"))

	mediaRoot := string(filepath.Separator) + "media"
	targetDir, err := domain.BuildAnimeRemuxTargetDir(filepath.Join(mediaRoot, "anime"), "Fate/stay\\night", "S02")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(mediaRoot, "anime", "Fate stay night", "Season 02"), targetDir)

	require.Equal(t, "Frieren TV-1", computeCommonRoot([]string{
		"Frieren TV-1/01.mkv",
		"Frieren TV-1\\Subs\\01.ass",
	}))
	require.Equal(t, "", computeCommonRoot([]string{
		"01.mkv",
		"Subs/01.ass",
	}))
	require.Equal(t, "", computeCommonRoot([]string{
		"DirA/01.mkv",
		"DirB/02.mkv",
	}))

	dlRoot := string(filepath.Separator) + "downloads"
	srcDir := filepath.Join(dlRoot, "ani-raw", "Frieren")
	require.ErrorIs(t, validateDistinctTargetDir(srcDir, srcDir, filepath.Join(srcDir, "Frieren", "Season 01")), domain.ErrAnimeProcTargetOverlapsSource)
	require.ErrorIs(t, validateDistinctTargetDir(srcDir, filepath.Join(srcDir, "library"), filepath.Join(srcDir, "library", "Frieren", "Season 01")), domain.ErrAnimeProcTargetOverlapsSource)
	require.NoError(t, validateDistinctTargetDir(srcDir, filepath.Join(dlRoot, "ani-raw-library"), filepath.Join(dlRoot, "ani-raw-library", "Frieren", "Season 01")))

	require.True(t, pathsOverlap(srcDir, srcDir, false))
	require.True(t, pathsOverlap(srcDir, filepath.Join(srcDir, "..c"), false))
	require.False(t, pathsOverlap(filepath.Join(dlRoot, "ani-raw"), filepath.Join(dlRoot, "ani-raw-library"), false))
	require.True(t, pathsOverlap(filepath.Join(dlRoot, "Anime"), filepath.Join(dlRoot, "anime", "raw"), true))
	require.False(t, pathsOverlap(filepath.Join(dlRoot, "Anime"), filepath.Join(dlRoot, "anime", "raw"), false))
}

func createTestSymlink(t *testing.T, target, linkPath string) bool {
	t.Helper()
	if err := os.Symlink(target, linkPath); err != nil {
		if runtime.GOOS == windowsOS {
			return false
		}
		require.NoError(t, err)
	}
	return true
}

func TestValidateDistinctTargetDir_BidirectionalSymlinksAndCase(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	mediaRoot := filepath.Join(base, "media", "anime")
	rawRoot := filepath.Join(mediaRoot, "raw", "Frieren")
	require.NoError(t, os.MkdirAll(rawRoot, 0o750))

	// Обратная вложенность: sourceDir внутри catSavePath (ani-raw = /media/anime/raw, ani-ready = /media/anime).
	require.ErrorIs(
		t,
		validateDistinctTargetDir(rawRoot, mediaRoot, filepath.Join(mediaRoot, "Frieren", "Season 01")),
		domain.ErrAnimeProcTargetOverlapsSource,
	)

	// Обратная вложенность: sourceDir внутри конечного targetDir.
	readyRoot := filepath.Join(base, "ready")
	seasonDir := filepath.Join(readyRoot, "Frieren", "Season 01")
	nestedSource := filepath.Join(seasonDir, "raw")
	require.NoError(t, os.MkdirAll(nestedSource, 0o750))
	require.ErrorIs(
		t,
		validateDistinctTargetDir(nestedSource, readyRoot, seasonDir),
		domain.ErrAnimeProcTargetOverlapsSource,
	)

	// Символическая ссылка на корень медиатеки, содержащий исходную загрузку (включая несуществующий подкаталог сезона).
	symlinkRoot := filepath.Join(base, "links")
	require.NoError(t, os.MkdirAll(symlinkRoot, 0o750))
	readyLink := filepath.Join(symlinkRoot, "ani-ready")
	if !createTestSymlink(t, mediaRoot, readyLink) {
		t.Skip("symlinks require elevated privileges on windows")
	}
	require.ErrorIs(
		t,
		validateDistinctTargetDir(rawRoot, readyLink, filepath.Join(readyLink, "Frieren", "Season 01")),
		domain.ErrAnimeProcTargetOverlapsSource,
	)

	// Относительная висячая символическая ссылка на ещё не созданный каталог категории, куда вложен sourceDir.
	realSub := filepath.Join(base, "real-sub")
	require.NoError(t, os.MkdirAll(realSub, 0o750))
	subLink := filepath.Join(symlinkRoot, "sub-link")
	require.NoError(t, os.Symlink(realSub, subLink))
	danglingRelLink := filepath.Join(subLink, "future-ready")
	require.NoError(t, os.Symlink(filepath.Join("..", "future-library"), danglingRelLink))
	futureRaw := filepath.Join(base, "future-library", "raw", "Frieren")
	require.ErrorIs(
		t,
		validateDistinctTargetDir(futureRaw, danglingRelLink, filepath.Join(danglingRelLink, "Frieren", "Season 01")),
		domain.ErrAnimeProcTargetOverlapsSource,
	)

	// Раздельные каталоги через symlink не конфликтуют.
	separateReady := filepath.Join(base, "separate-ready")
	require.NoError(t, os.MkdirAll(separateReady, 0o750))
	separateLink := filepath.Join(symlinkRoot, "separate-ready")
	require.NoError(t, os.Symlink(separateReady, separateLink))
	require.NoError(
		t,
		validateDistinctTargetDir(rawRoot, separateLink, filepath.Join(separateLink, "Frieren", "Season 01")),
	)

	if isCaseInsensitiveOS() {
		upperCat := strings.ToUpper(mediaRoot)
		require.ErrorIs(
			t,
			validateDistinctTargetDir(rawRoot, upperCat, filepath.Join(upperCat, "Frieren", "Season 01")),
			domain.ErrAnimeProcTargetOverlapsSource,
		)
	}
}

func TestService_ProcessAnime_ValidationAndClientErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("rejects missing mandatory plan fields before calling qBittorrent", func(t *testing.T) {
		t.Parallel()

		qbit := &fakeTorrentClient{}
		svc := newTestService(qbit, &fakeHistoryStore{}, Options{EnrichedCategory: "ani-ready"})

		cases := []struct {
			name   string
			mutate func(*domain.AnimeEnrichmentPlan)
		}{
			{name: "empty hash", mutate: func(p *domain.AnimeEnrichmentPlan) { p.TorrentHash = " " }},
			{name: "empty title", mutate: func(p *domain.AnimeEnrichmentPlan) { p.Title = "" }},
			{name: "invalid sanitized title", mutate: func(p *domain.AnimeEnrichmentPlan) { p.Title = "///" }},
			{name: "empty season code", mutate: func(p *domain.AnimeEnrichmentPlan) { p.SeasonCode = "" }},
			{name: "no episodes", mutate: func(p *domain.AnimeEnrichmentPlan) { p.Episodes = nil }},
		}

		for _, tc := range cases {
			plan := sampleFlatPlan()
			tc.mutate(&plan)
			_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyFlatRename})
			require.Error(t, err, tc.name)
			require.Empty(t, qbit.calls, tc.name)
		}
	})

	t.Run("rejects invalid strategy with ErrAnimeProcInvalidStrategy", func(t *testing.T) {
		t.Parallel()

		qbit := &fakeTorrentClient{}
		svc := newTestService(qbit, &fakeHistoryStore{}, Options{EnrichedCategory: "ani-ready"})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.AnimeStrategy("unknown"),
		})
		require.ErrorIs(t, err, domain.ErrAnimeProcInvalidStrategy)
		require.Empty(t, qbit.calls)
	})

	t.Run("rejects nil torrent client", func(t *testing.T) {
		t.Parallel()

		svc := newTestService(nil, &fakeHistoryStore{}, Options{EnrichedCategory: "ani-ready"})
		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)
	})

	t.Run("propagates qBittorrent unavailable and download not found without mutations", func(t *testing.T) {
		t.Parallel()

		qbitUnavail := &fakeTorrentClient{getDownloadErr: domain.ErrAnimeProcQBittorrentUnavailable}
		history := &fakeHistoryStore{}
		svc := newTestService(qbitUnavail, history, Options{EnrichedCategory: "ani-ready"})
		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: sampleFlatPlan(), Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)
		require.Equal(t, []string{"GetRemuxFinalization:h-frieren"}, history.calls)

		qbitMissing := &fakeTorrentClient{}
		svc2 := newTestService(qbitMissing, history, Options{EnrichedCategory: "ani-ready"})
		_, err = svc2.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: sampleFlatPlan(), Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrAnimeProcDownloadNotFound)
		require.Equal(t, []string{"GetRemuxFinalization:h-frieren", "GetRemuxFinalization:h-frieren"}, history.calls)
	})

	t.Run("rejects empty download save path without mutations", func(t *testing.T) {
		t.Parallel()

		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "h-frieren", SavePath: "   "}},
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})
		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: sampleFlatPlan(), Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrAnimeProcSourcePathMissing)
		require.Empty(t, qbit.renames)
		require.Equal(t, []string{"GetRemuxFinalization:h-frieren"}, history.calls)
	})

	t.Run("propagates qBittorrent error from GetCategorySavePath", func(t *testing.T) {
		t.Parallel()

		qbit := &fakeTorrentClient{
			downloads:   []TorrentDownload{{Hash: "h-frieren", SavePath: "/dl/ani-raw"}},
			categoryErr: domain.ErrAnimeProcQBittorrentUnavailable,
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})
		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: sampleFlatPlan(), Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)
		require.Empty(t, qbit.renames)
		require.Equal(t, []string{"GetRemuxFinalization:h-frieren"}, history.calls)
	})

	t.Run("rejects flat_rename when EnrichedCategory is not configured in normal mode", func(t *testing.T) {
		t.Parallel()

		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "h-frieren", SavePath: "/dl/ani-raw"}},
		}
		svc := newTestService(qbit, &fakeHistoryStore{}, Options{})
		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: sampleFlatPlan(), Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrAnimeProcTargetCategoryNotSet)
		require.Empty(t, qbit.renames)
	})
}

func TestService_ProcessAnime_DefaultStrategyFallback(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	rawDir := t.TempDir()

	plan := sampleFlatPlan()
	plan.DefaultStrategy = ""
	plan.SelectedStrategy = ""

	qbit := &fakeTorrentClient{
		downloads: []TorrentDownload{{Hash: "h-frieren", SavePath: rawDir, State: "uploading"}},
	}
	history := &fakeHistoryStore{}
	svc := newTestService(qbit, history, Options{
		EnrichedCategory: "ani-ready",
		DefaultStrategy:  domain.StrategyFlatRename,
	})

	res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
		Plan:   plan,
		DryRun: true,
	})
	require.NoError(t, err)
	require.Equal(t, domain.StrategyFlatRename, res.Strategy)
	require.Equal(t, domain.AnimeProcessStateDryRun, res.State)
}

func TestService_ProcessAnime_FlatRenameDryRun(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	rawDir := filepath.Join(t.TempDir(), "ani-raw")
	readyDir := filepath.Join(t.TempDir(), "ani-ready")
	require.NoError(t, os.MkdirAll(rawDir, 0o750))
	require.NoError(t, os.MkdirAll(readyDir, 0o750))

	plan := sampleFlatPlan()
	qbit := &fakeTorrentClient{
		downloads: []TorrentDownload{{
			Hash:     "h-frieren",
			SavePath: rawDir,
			AutoTMM:  true,
			State:    "uploading",
		}},
		categorySavePath: map[string]string{
			"ani-ready": readyDir,
		},
	}
	history := &fakeHistoryStore{}
	svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})

	res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
		Plan:     plan,
		Strategy: domain.StrategyFlatRename,
		DryRun:   true,
	})
	require.NoError(t, err)
	require.True(t, res.DryRun)
	require.Equal(t, domain.AnimeProcessStateDryRun, res.State)
	require.Equal(t, domain.StrategyFlatRename, res.Strategy)
	require.Equal(t, rawDir, res.SourcePath)
	require.Equal(t, filepath.Join(readyDir, "Frieren TV-1"), res.TargetPath)
	require.Equal(t, "ani-ready", res.TargetCategory)

	// Никаких мутаций qBittorrent, ФС и БД (только read-only проверка прошлых артефактов remux).
	require.Empty(t, qbit.renames)
	require.Empty(t, qbit.categories)
	require.Empty(t, qbit.tagCalls)
	require.Equal(t, []string{
		"GetIncompleteRemux:h-frieren",
		"ListExternalArtifacts:h-frieren",
		"ListAnimeTargetPathOwners:h-frieren",
	}, history.calls)

	_, statErr := os.Stat(filepath.Join(readyDir, "Frieren TV-1", "Fonts", ".ignore"))
	require.ErrorIs(t, statErr, os.ErrNotExist)
	_, statRawErr := os.Stat(filepath.Join(rawDir, "Frieren TV-1", "Fonts", ".ignore"))
	require.ErrorIs(t, statRawErr, os.ErrNotExist)

	// Проверяем плановые операции: эпизоды, дорожки (с дедупликацией), постер, extra (с дедупликацией) и .ignore.
	expectedOps := []domain.AnimePlannedFileOp{
		{Kind: "episode", SourcePath: "Frieren TV-1/Specials/Frieren SP00.mkv", TargetPath: "Frieren TV-1/Frieren - S01E00.mkv"},
		{Kind: "episode", SourcePath: "Frieren TV-1/Frieren S1 ep.01.mkv", TargetPath: "Frieren TV-1/Frieren - S01E01.mkv"},
		{Kind: "track", SourcePath: "Frieren TV-1/RUS Sound/[anilibria]/ep01.mka", TargetPath: "Frieren TV-1/Frieren - S01E01.ru.anilibria.mka", Language: "ru", Group: "anilibria"},
		{Kind: "track", SourcePath: "Frieren TV-1/RUS Subs/[Crunchyroll]/ep01_full.ass", TargetPath: "Frieren TV-1/Frieren - S01E01.ru.Crunchyroll.ass", Language: "ru", Group: "Crunchyroll"},
		{Kind: "track", SourcePath: "Frieren TV-1/RUS Subs/[Crunchyroll]/ep01_signs.ass", TargetPath: "Frieren TV-1/Frieren - S01E01.ru.Crunchyroll (2).ass", Language: "ru", Group: "Crunchyroll"},
		{Kind: "poster", SourcePath: "Frieren TV-1/a/poster.jpg", TargetPath: "Frieren TV-1/poster.jpg"},
		{Kind: "extra", SourcePath: "Frieren TV-1/OP/intro.mkv", TargetPath: "Frieren TV-1/extras/intro.mkv"},
		{Kind: "extra", SourcePath: "Frieren TV-1/ED/intro.mkv", TargetPath: "Frieren TV-1/extras/intro (2).mkv"},
		{Kind: "ignore", TargetPath: filepath.Join(readyDir, "Frieren TV-1", "Fonts", ".ignore")},
		{Kind: "ignore", TargetPath: filepath.Join(readyDir, "Frieren TV-1", "RUS Sound", ".ignore")},
	}
	require.Equal(t, expectedOps, res.Operations)
}

func TestService_ProcessAnime_FlatRenameExecutionAndIgnoreIsolation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("renames episodes, tracks, poster, extras, creates ignore only in non-selected subdirs and saves history", func(t *testing.T) {
		t.Parallel()

		saveDir := filepath.Join(t.TempDir(), "ani-raw")
		require.NoError(t, os.MkdirAll(filepath.Join(saveDir, "Frieren TV-1"), 0o750))

		plan := sampleFlatPlan()
		// Добавим постер уже на нужном месте во втором эпизоде? Нет, добавим уже переименованный эпизод через отдельный кейс,
		// а здесь проверим полный цикл.
		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{
				Hash:     "h-frieren",
				SavePath: saveDir,
				AutoTMM:  false,
				State:    "uploading",
			}},
		}
		history := &fakeHistoryStore{
			returnedFlatID: "published-flat-uuid",
			checkpoint: &domain.AnimeRemuxCheckpoint{
				TorrentHash: "h-frieren",
				CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
					{EpisodeNumber: 1, TargetFilePath: "/stale/ep01.mkv"},
				},
			},
		}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})
		svc.SetScopeCapturer(&fakeScopeCapturer{
			identities: map[string]domain.FileIdentity{
				filepath.Join(saveDir, "Frieren TV-1", "Fonts", ".ignore"):     {DeviceID: 1, Inode: 101, Size: 0, ModTimeUnixNano: 111},
				filepath.Join(saveDir, "Frieren TV-1", "RUS Sound", ".ignore"): {DeviceID: 1, Inode: 102, Size: 0, ModTimeUnixNano: 222},
			},
		})

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     plan,
			Strategy: domain.StrategyFlatRename,
		})
		require.NoError(t, err)
		require.False(t, res.DryRun)
		require.Equal(t, domain.AnimeProcessStateCompleted, res.State)
		require.Equal(t, filepath.Join(saveDir, "Frieren TV-1"), res.TargetPath)
		require.Equal(t, "ani-ready", res.TargetCategory)

		// Проверяем переименования (невыбранные файлы из SkippedFiles не переименовываются).
		require.Equal(t, []renameCall{
			{hash: "h-frieren", oldPath: "Frieren TV-1/Specials/Frieren SP00.mkv", newPath: "Frieren TV-1/Frieren - S01E00.mkv"},
			{hash: "h-frieren", oldPath: "Frieren TV-1/Frieren S1 ep.01.mkv", newPath: "Frieren TV-1/Frieren - S01E01.mkv"},
			{hash: "h-frieren", oldPath: "Frieren TV-1/RUS Sound/[anilibria]/ep01.mka", newPath: "Frieren TV-1/Frieren - S01E01.ru.anilibria.mka"},
			{hash: "h-frieren", oldPath: "Frieren TV-1/RUS Subs/[Crunchyroll]/ep01_full.ass", newPath: "Frieren TV-1/Frieren - S01E01.ru.Crunchyroll.ass"},
			{hash: "h-frieren", oldPath: "Frieren TV-1/RUS Subs/[Crunchyroll]/ep01_signs.ass", newPath: "Frieren TV-1/Frieren - S01E01.ru.Crunchyroll (2).ass"},
			{hash: "h-frieren", oldPath: "Frieren TV-1/a/poster.jpg", newPath: "Frieren TV-1/poster.jpg"},
			{hash: "h-frieren", oldPath: "Frieren TV-1/OP/intro.mkv", newPath: "Frieren TV-1/extras/intro.mkv"},
			{hash: "h-frieren", oldPath: "Frieren TV-1/ED/intro.mkv", newPath: "Frieren TV-1/extras/intro (2).mkv"},
		}, qbit.renames)

		require.Equal(t, []categoryCall{{hash: "h-frieren", category: "ani-ready"}}, qbit.categories)
		require.Empty(t, qbit.tagCalls)

		// .ignore создан только в Fonts и RUS Sound; корень и extras/Extras не затронуты.
		fontsIgnore := filepath.Join(saveDir, "Frieren TV-1", "Fonts", ".ignore")
		rusSoundIgnore := filepath.Join(saveDir, "Frieren TV-1", "RUS Sound", ".ignore")
		require.FileExists(t, fontsIgnore)
		require.FileExists(t, rusSoundIgnore)

		_, rootIgnoreErr := os.Stat(filepath.Join(saveDir, "Frieren TV-1", ".ignore"))
		require.ErrorIs(t, rootIgnoreErr, os.ErrNotExist)
		_, saveRootIgnoreErr := os.Stat(filepath.Join(saveDir, ".ignore"))
		require.ErrorIs(t, saveRootIgnoreErr, os.ErrNotExist)
		_, extrasIgnoreErr := os.Stat(filepath.Join(saveDir, "Frieren TV-1", "Extras", ".ignore"))
		require.ErrorIs(t, extrasIgnoreErr, os.ErrNotExist)
		_, lowerExtrasIgnoreErr := os.Stat(filepath.Join(saveDir, "Frieren TV-1", "extras", ".ignore"))
		require.ErrorIs(t, lowerExtrasIgnoreErr, os.ErrNotExist)

		// История и реестр артефактов обновлены атомарно через SaveCompletedFlatRename.
		require.Len(t, history.savedAnime, 1)
		saved := history.savedAnime[0]
		require.NotEmpty(t, saved.ID)
		require.Equal(t, "published-flat-uuid", res.HistoryID)
		require.NotEqual(t, saved.ID, res.HistoryID)
		require.Equal(t, "h-frieren", saved.TorrentHash)
		require.Equal(t, "Frieren", saved.Title)
		require.Equal(t, 1, saved.Season)
		require.Equal(t, string(domain.StrategyFlatRename), saved.Strategy)
		require.Equal(t, string(domain.StatusCompleted), saved.ProcessingStatus)
		require.True(t, saved.Applied)
		require.Equal(t, saveDir, saved.SavePath)
		require.Equal(t, []string{"anilibria"}, saved.VoiceGroups)
		require.Equal(t, []string{"Crunchyroll"}, saved.SubtitleGroups)
		require.Equal(t, "%* S%s ep.%e%*", saved.CustomPattern)

		var restoredPlan domain.AnimeEnrichmentPlan
		require.NoError(t, json.Unmarshal([]byte(saved.PlanJSON), &restoredPlan))
		require.Equal(t, "h-frieren", restoredPlan.TorrentHash)
		require.Len(t, restoredPlan.Episodes, 2)

		require.Equal(t, []string{
			"GetRemuxFinalization:h-frieren",
			"GetIncompleteRemux:h-frieren",
			"ListExternalArtifacts:h-frieren",
			"ListAnimeTargetPathOwners:h-frieren",
			"SaveCompletedFlatRename:h-frieren",
		}, history.calls)
		require.Empty(t, history.checkpoint.CompletedEpisodes)
		require.Equal(t, []string{"h-frieren"}, history.deletedRemuxHash)
		require.Equal(t, domain.CategoryAnime, history.replacedType)
		require.Equal(t, "h-frieren", history.replacedHash)
		require.Equal(t, []domain.ExternalArtifact{
			{
				ContentType: domain.CategoryAnime,
				TorrentHash: "h-frieren",
				Kind:        domain.ArtifactIgnoreFile,
				FilePath:    fontsIgnore,
				Identity:    domain.FileIdentity{DeviceID: 1, Inode: 101, Size: 0, ModTimeUnixNano: 111},
			},
			{
				ContentType: domain.CategoryAnime,
				TorrentHash: "h-frieren",
				Kind:        domain.ArtifactIgnoreFile,
				FilePath:    rusSoundIgnore,
				Identity:    domain.FileIdentity{DeviceID: 1, Inode: 102, Size: 0, ModTimeUnixNano: 222},
			},
		}, history.replacedArts)
		require.Len(t, history.savedFlatFacts, 1)
		fact := history.savedFlatFacts[0]
		require.Equal(t, domain.HistoryReportVersion, fact.ReportVersion)
		require.False(t, fact.Revision.Empty())
		require.Equal(t, "ani-ready", fact.Category)
		require.Equal(t, saveDir, fact.SourcePath)
		require.Equal(t, filepath.Join(saveDir, "Frieren TV-1"), fact.TargetPath)
		require.Equal(t, domain.StrategyFlatRename, fact.Summary.Strategy)
		require.Equal(t, 2, fact.Summary.EpisodeCount)
		require.True(t, fact.Summary.HasPoster)
		require.True(t, fact.Summary.HasExtra)
		require.Len(t, fact.Files, 2)
		require.Len(t, fact.Scopes, 1)
		require.Equal(t, saveDir, fact.Scopes[0].Root)
		require.Empty(t, fact.Scopes[0].SharedPaths)
		require.ElementsMatch(t, []string{
			filepath.Join(saveDir, "Frieren TV-1"),
			filepath.Join(saveDir, "Frieren TV-1", "Fonts"),
			filepath.Join(saveDir, "Frieren TV-1", "RUS Sound"),
		}, fact.Scopes[0].PrivateDirs)
		require.Empty(t, fact.Scopes[0].Paths)
		require.Equal(t, string(domain.ModeAuto), saved.Mode)
		require.Equal(t, domain.ComputePlanDigest([]byte(saved.PlanJSON)), saved.PlanDigest)
		require.NotEmpty(t, saved.PlanDigest)
	})

	t.Run("records manual mode and plan digest in flat_rename history", func(t *testing.T) {
		t.Parallel()

		saveDir := filepath.Join(t.TempDir(), "ani-raw")
		require.NoError(t, os.MkdirAll(filepath.Join(saveDir, "Frieren TV-1"), 0o750))

		plan := sampleFlatPlan()
		plan.Mode = domain.ModeManual
		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "h-frieren", SavePath: saveDir, State: "uploading"}},
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})
		svc.SetScopeCapturer(&fakeScopeCapturer{
			identities: map[string]domain.FileIdentity{
				filepath.Join(saveDir, "Frieren TV-1", "Fonts", ".ignore"):     {DeviceID: 1, Inode: 201, Size: 0, ModTimeUnixNano: 111},
				filepath.Join(saveDir, "Frieren TV-1", "RUS Sound", ".ignore"): {DeviceID: 1, Inode: 202, Size: 0, ModTimeUnixNano: 222},
			},
		})

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     plan,
			Strategy: domain.StrategyFlatRename,
		})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateCompleted, res.State)
		require.Len(t, history.savedAnime, 1)
		saved := history.savedAnime[0]
		require.Equal(t, string(domain.ModeManual), saved.Mode)
		require.Equal(t, domain.ComputePlanDigest([]byte(saved.PlanJSON)), saved.PlanDigest)
		require.NotEmpty(t, saved.PlanDigest)
	})

	t.Run("works without commonRoot and skips redundant RenameFile when already at target", func(t *testing.T) {
		t.Parallel()

		saveDir := filepath.Join(t.TempDir(), "flat-root")
		require.NoError(t, os.MkdirAll(saveDir, 0o750))

		plan := domain.AnimeEnrichmentPlan{
			TorrentHash:     "h-no-root",
			Title:           "Bocchi",
			SeasonCode:      "S01",
			DefaultStrategy: domain.StrategyFlatRename,
			PosterFile:      "poster.jpg",
			FontFiles:       []string{"Fonts/font.ttf"},
			SkippedFiles:    []string{"skipped_at_root.mkv", "extras/ignored.txt"},
			Episodes: []domain.AnimeEpisodePlan{
				{
					EpisodeNumber:   1,
					EpisodeCode:     "E01",
					VideoSourcePath: "Bocchi - S01E01.mkv",
					BaseTargetName:  "Bocchi - S01E01",
					FlatVideoTarget: "Bocchi - S01E01.mkv",
				},
			},
		}

		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "h-no-root", SavePath: saveDir, State: "uploading"}},
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})
		svc.SetScopeCapturer(&fakeScopeCapturer{
			identities: map[string]domain.FileIdentity{
				filepath.Join(saveDir, "Fonts", ".ignore"): {DeviceID: 1, Inode: 301, Size: 0, ModTimeUnixNano: 111},
			},
		})

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyFlatRename})
		require.NoError(t, err)
		require.Equal(t, saveDir, res.TargetPath)
		require.Empty(t, qbit.renames) // оба файла уже на целевых путях
		require.FileExists(t, filepath.Join(saveDir, "Fonts", ".ignore"))
		require.Equal(t, []string{filepath.Join(saveDir, "Fonts")}, history.savedFlatFacts[0].Scopes[0].PrivateDirs)
		_, rootErr := os.Stat(filepath.Join(saveDir, ".ignore"))
		require.ErrorIs(t, rootErr, os.ErrNotExist)
		_, extrasErr := os.Stat(filepath.Join(saveDir, "extras", ".ignore"))
		require.ErrorIs(t, extrasErr, os.ErrNotExist)
	})

	t.Run("fails without completion state when scope capturer is missing", func(t *testing.T) {
		t.Parallel()

		saveDir := filepath.Join(t.TempDir(), "ani-raw")
		require.NoError(t, os.MkdirAll(filepath.Join(saveDir, "Frieren TV-1"), 0o750))
		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "h-frieren", SavePath: saveDir, State: "uploading"}},
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: sampleFlatPlan(), Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrApplyHistorySaveFailed)
		var partial *domain.ApplyPartialError
		require.ErrorAs(t, err, &partial)
		require.True(t, partial.ExternalSucceeded)
		require.Empty(t, history.savedAnime)
	})

	t.Run("fails without completion state when scope capture fails", func(t *testing.T) {
		t.Parallel()

		saveDir := filepath.Join(t.TempDir(), "ani-raw")
		require.NoError(t, os.MkdirAll(filepath.Join(saveDir, "Frieren TV-1"), 0o750))
		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "h-frieren", SavePath: saveDir, State: "uploading"}},
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})
		svc.SetScopeCapturer(&fakeScopeCapturer{err: errors.New("capture denied")})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: sampleFlatPlan(), Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrApplyHistorySaveFailed)
		var partial *domain.ApplyPartialError
		require.ErrorAs(t, err, &partial)
		require.True(t, partial.ExternalSucceeded)
		require.Empty(t, history.savedAnime)
	})
}

func TestService_ProcessAnime_FlatRenameAutoTMMMoveWait(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("waits for qBittorrent move before creating ignore files in finalSavePath", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		require.NoError(t, os.MkdirAll(rawDir, 0o750))
		require.NoError(t, os.MkdirAll(readyDir, 0o750))

		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{
				{Hash: "h-frieren", SavePath: rawDir, AutoTMM: true, State: "uploading"},
				{Hash: "h-frieren", SavePath: rawDir, AutoTMM: true, State: "moving"},
				{Hash: "h-frieren", SavePath: readyDir, AutoTMM: true, State: "uploading"},
			},
			categorySavePath: map[string]string{
				"ani-ready": readyDir,
			},
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})
		svc.SetScopeCapturer(&fakeScopeCapturer{
			identities: map[string]domain.FileIdentity{
				filepath.Join(readyDir, "Frieren TV-1", "Fonts", ".ignore"):     {DeviceID: 1, Inode: 401, Size: 0, ModTimeUnixNano: 111},
				filepath.Join(readyDir, "Frieren TV-1", "RUS Sound", ".ignore"): {DeviceID: 1, Inode: 402, Size: 0, ModTimeUnixNano: 222},
			},
		})

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateCompleted, res.State)
		require.Equal(t, filepath.Join(readyDir, "Frieren TV-1"), res.TargetPath)

		// .ignore создан только в конечном каталоге readyDir, а не в ani-raw.
		require.FileExists(t, filepath.Join(readyDir, "Frieren TV-1", "Fonts", ".ignore"))
		_, rawIgnoreErr := os.Stat(filepath.Join(rawDir, "Frieren TV-1", "Fonts", ".ignore"))
		require.ErrorIs(t, rawIgnoreErr, os.ErrNotExist)
		require.Equal(t, readyDir, history.savedAnime[0].SavePath)
		require.Equal(t, history.savedAnime[0].ID, res.HistoryID)
		require.Len(t, history.savedFlatFacts, 1)
		require.Equal(t, rawDir, history.savedFlatFacts[0].SourcePath)
		require.Equal(t, filepath.Join(readyDir, "Frieren TV-1"), history.savedFlatFacts[0].TargetPath)
		require.Len(t, history.savedFlatFacts[0].Scopes, 1)
		require.Equal(t, readyDir, history.savedFlatFacts[0].Scopes[0].Root)
	})

	t.Run("returns error and skips ignore and history when AutoTMM move times out", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")

		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{
				{Hash: "h-frieren", SavePath: rawDir, AutoTMM: true, State: "uploading"},
				{Hash: "h-frieren", SavePath: rawDir, AutoTMM: true, State: "moving"},
			},
			categorySavePath: map[string]string{
				"ani-ready": readyDir,
			},
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})
		svc.moveWaitTimeout = 25 * time.Millisecond
		svc.movePollInterval = 5 * time.Millisecond

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.Error(t, err)
		require.Empty(t, history.savedAnime)
		_, rawIgnoreErr := os.Stat(filepath.Join(rawDir, "Frieren TV-1", "Fonts", ".ignore"))
		require.ErrorIs(t, rawIgnoreErr, os.ErrNotExist)
		_, readyIgnoreErr := os.Stat(filepath.Join(readyDir, "Frieren TV-1", "Fonts", ".ignore"))
		require.ErrorIs(t, readyIgnoreErr, os.ErrNotExist)
	})
}

func TestService_ProcessAnime_FlatRenameFailuresPreventSuccess(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("stops immediately on RenameFile error without SetCategory, ignore files, or completed history", func(t *testing.T) {
		t.Parallel()

		saveDir := filepath.Join(t.TempDir(), "ani-raw")
		renameBoom := errors.New("rename failed")
		qbit := &fakeTorrentClient{
			downloads:   []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: saveDir, State: "uploading"}},
			renameErrAt: 2,
			renameErr:   renameBoom,
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.ErrorIs(t, err, domain.ErrApplyPartialExecution)
		require.ErrorIs(t, err, renameBoom)
		require.NotErrorIs(t, err, domain.ErrApplyHistorySaveFailed)

		var partial *domain.ApplyPartialError
		require.ErrorAs(t, err, &partial)
		require.Equal(t, domain.CategoryAnime, partial.ContentType)
		require.Equal(t, "h-frieren", partial.TorrentHash)
		require.Equal(t, domain.ApplyStageRename, partial.FailedStage)
		require.False(t, partial.ExternalSucceeded)
		require.Len(t, partial.ExecutedSteps, 1)
		require.Equal(t, domain.ApplyStepKindRename, partial.ExecutedSteps[0].Kind)
		require.Equal(t, "Frieren TV-1/Specials/Frieren SP00.mkv", partial.ExecutedSteps[0].SourcePath)
		require.Len(t, partial.RemainingSteps, 10)
		require.Equal(t, domain.ApplyStepKindRename, partial.RemainingSteps[0].Kind)
		require.Equal(t, "Frieren TV-1/Frieren S1 ep.01.mkv", partial.RemainingSteps[0].SourcePath)
		require.Equal(t, domain.ApplyStepKindCategory, partial.RemainingSteps[7].Kind)
		require.Equal(t, domain.ApplyStepKindIgnore, partial.RemainingSteps[8].Kind)
		require.Equal(t, domain.ApplyStepKindIgnore, partial.RemainingSteps[9].Kind)

		require.Len(t, qbit.renames, 2)
		require.Empty(t, qbit.categories)
		require.Empty(t, history.savedAnime)
		_, ignoreErr := os.Stat(filepath.Join(saveDir, "Frieren TV-1", "Fonts", ".ignore"))
		require.ErrorIs(t, ignoreErr, os.ErrNotExist)
	})

	t.Run("stops on SetCategory error without ignore files or completed history", func(t *testing.T) {
		t.Parallel()

		saveDir := filepath.Join(t.TempDir(), "ani-raw")
		catBoom := errors.New("set category failed")
		qbit := &fakeTorrentClient{
			downloads:      []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: saveDir, State: "uploading"}},
			setCategoryErr: catBoom,
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.ErrorIs(t, err, domain.ErrApplyPartialExecution)
		require.ErrorIs(t, err, catBoom)

		var partial *domain.ApplyPartialError
		require.ErrorAs(t, err, &partial)
		require.Equal(t, domain.CategoryAnime, partial.ContentType)
		require.Equal(t, domain.ApplyStageSetCategory, partial.FailedStage)
		require.False(t, partial.ExternalSucceeded)
		require.Len(t, partial.ExecutedSteps, 8)
		require.Len(t, partial.RemainingSteps, 3)
		require.Equal(t, domain.ApplyStepKindCategory, partial.RemainingSteps[0].Kind)
		require.Equal(t, "ani-ready", partial.RemainingSteps[0].TargetPath)
		require.Equal(t, domain.ApplyStepKindIgnore, partial.RemainingSteps[1].Kind)
		require.Equal(t, domain.ApplyStepKindIgnore, partial.RemainingSteps[2].Kind)

		require.NotEmpty(t, qbit.renames)
		require.Len(t, qbit.categories, 1)
		require.Empty(t, history.savedAnime)
		_, ignoreErr := os.Stat(filepath.Join(saveDir, "Frieren TV-1", "Fonts", ".ignore"))
		require.ErrorIs(t, ignoreErr, os.ErrNotExist)
	})

	t.Run("reports partial failure on AutoTMM move timeout with executed renames and category and remaining ignore steps", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")

		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{
				{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, AutoTMM: true, State: "uploading"},
				{Hash: "h-frieren", Category: "ani-ready", SavePath: rawDir, AutoTMM: true, State: "moving"},
			},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})
		svc.moveWaitTimeout = 25 * time.Millisecond
		svc.movePollInterval = 5 * time.Millisecond

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.ErrorIs(t, err, domain.ErrApplyPartialExecution)
		require.ErrorIs(t, err, context.DeadlineExceeded)

		var partial *domain.ApplyPartialError
		require.ErrorAs(t, err, &partial)
		require.Equal(t, domain.ApplyStageWaitMove, partial.FailedStage)
		require.False(t, partial.ExternalSucceeded)
		require.Len(t, partial.ExecutedSteps, 9)
		require.Equal(t, domain.ApplyStepKindCategory, partial.ExecutedSteps[8].Kind)
		require.Len(t, partial.RemainingSteps, 2)
		require.Equal(t, domain.ApplyStepKindIgnore, partial.RemainingSteps[0].Kind)
		require.Equal(t, domain.ApplyStepKindIgnore, partial.RemainingSteps[1].Kind)
		require.Empty(t, history.savedAnime)
	})

	t.Run("reports partial failure when writing second ignore file fails", func(t *testing.T) {
		t.Parallel()

		saveDir := filepath.Join(t.TempDir(), "ani-raw")
		rootDir := filepath.Join(saveDir, "Frieren TV-1")
		require.NoError(t, os.MkdirAll(rootDir, 0o750))
		// Блокируем создание каталога RUS Sound/.ignore обычным файлом на месте каталога RUS Sound.
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, "RUS Sound"), []byte("blocker"), 0o600))

		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: saveDir, State: "uploading"}},
		}
		history := &fakeHistoryStore{}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.ErrorIs(t, err, domain.ErrApplyPartialExecution)
		require.NotErrorIs(t, err, domain.ErrApplyHistorySaveFailed)

		var partial *domain.ApplyPartialError
		require.ErrorAs(t, err, &partial)
		require.Equal(t, domain.ApplyStageWriteIgnore, partial.FailedStage)
		require.False(t, partial.ExternalSucceeded)
		require.Len(t, partial.ExecutedSteps, 10)
		require.Equal(t, domain.ApplyStepKindIgnore, partial.ExecutedSteps[9].Kind)
		require.Equal(t, filepath.Join(rootDir, "Fonts", ".ignore"), partial.ExecutedSteps[9].TargetPath)
		require.Len(t, partial.RemainingSteps, 1)
		require.Equal(t, domain.ApplyStepKindIgnore, partial.RemainingSteps[0].Kind)
		require.Equal(t, filepath.Join(rootDir, "RUS Sound", ".ignore"), partial.RemainingSteps[0].TargetPath)
		require.Empty(t, history.savedAnime)
	})

	t.Run("distinguishes SaveCompletedFlatRename failure after all external flat_rename steps succeeded", func(t *testing.T) {
		t.Parallel()

		saveDir := filepath.Join(t.TempDir(), "ani-raw")
		require.NoError(t, os.MkdirAll(filepath.Join(saveDir, "Frieren TV-1"), 0o750))
		dbErr := errors.New("sqlite disk full")
		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: saveDir, State: "uploading"}},
		}
		history := &fakeHistoryStore{saveCompletedErr: dbErr}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})
		svc.SetScopeCapturer(&fakeScopeCapturer{
			identities: map[string]domain.FileIdentity{
				filepath.Join(saveDir, "Frieren TV-1", "Fonts", ".ignore"):     {DeviceID: 1, Inode: 401, Size: 0, ModTimeUnixNano: 111},
				filepath.Join(saveDir, "Frieren TV-1", "RUS Sound", ".ignore"): {DeviceID: 1, Inode: 402, Size: 0, ModTimeUnixNano: 222},
			},
		})

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.ErrorIs(t, err, domain.ErrApplyHistorySaveFailed)
		require.ErrorIs(t, err, dbErr)
		require.NotErrorIs(t, err, domain.ErrApplyPartialExecution)
		require.Empty(t, res.State)
		require.Empty(t, res.HistoryID)
		require.Empty(t, history.savedAnime)

		var partial *domain.ApplyPartialError
		require.ErrorAs(t, err, &partial)
		require.Equal(t, domain.CategoryAnime, partial.ContentType)
		require.Equal(t, "h-frieren", partial.TorrentHash)
		require.Equal(t, domain.ApplyStageSaveHistory, partial.FailedStage)
		require.True(t, partial.ExternalSucceeded)
		require.Len(t, partial.ExecutedSteps, 11)
		require.Empty(t, partial.RemainingSteps)
	})
}

func sampleRemuxPlan() domain.AnimeEnrichmentPlan {
	plan := sampleFlatPlan()
	plan.DefaultStrategy = domain.StrategyRemux
	plan.SelectedStrategy = domain.StrategyRemux
	plan.Episodes[0].BuildFingerprint = "fp-ep0"
	plan.Episodes[1].BuildFingerprint = "fp-ep1"
	return plan
}

func writeTestFile(t *testing.T, path string, size int) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	data := make([]byte, size)
	for i := range data {
		data[i] = byte('a' + (i % 26))
	}
	require.NoError(t, os.WriteFile(path, data, 0o600))
}

func createSamplePlanSourceFiles(t *testing.T, sourceDir string, plan *domain.AnimeEnrichmentPlan) {
	t.Helper()
	for i := range plan.Episodes {
		ep := &plan.Episodes[i]
		writeTestFile(t, filepath.Join(sourceDir, filepath.FromSlash(ep.VideoSourcePath)), 1000*(i+1))
		for j := range ep.Tracks {
			writeTestFile(t, filepath.Join(sourceDir, filepath.FromSlash(ep.Tracks[j].SourcePath)), 200*(j+1))
		}
	}
	for i, font := range plan.FontFiles {
		writeTestFile(t, filepath.Join(sourceDir, filepath.FromSlash(font)), 100*(i+1))
	}
	if plan.PosterFile != "" {
		writeTestFile(t, filepath.Join(sourceDir, filepath.FromSlash(plan.PosterFile)), 300)
	}
	for i, extra := range plan.ExtraFiles {
		writeTestFile(t, filepath.Join(sourceDir, filepath.FromSlash(extra)), 400*(i+1))
	}
}

func TestService_ProcessAnime_RemuxPreconditions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("rejects when EnrichedCategory is empty or missing in qBittorrent", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		plan := sampleRemuxPlan()

		for _, dryRun := range []bool{false, true} {
			qbit := &fakeTorrentClient{
				downloads: []TorrentDownload{{Hash: "h-frieren", Category: "ani", SavePath: rawDir, State: "uploading"}},
			}
			history := &fakeHistoryStore{}
			runner := &fakeRemuxRunner{}
			disk := &fakeDiskSpaceChecker{}
			svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, disk, Options{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

			_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux, DryRun: dryRun})
			require.ErrorIs(t, err, domain.ErrAnimeProcTargetCategoryNotSet)
			checkCalled, inputs := runner.snapshot()
			require.False(t, checkCalled)
			require.Empty(t, inputs)
			diskCalled, _, _, _ := disk.snapshot()
			require.False(t, diskCalled)
			calls, _, _, _, _ := history.snapshot()
			for _, c := range calls {
				require.NotContains(t, c, "SaveAnime")
				require.NotContains(t, c, "StageRemuxCompletion")
			}
		}

		qbitMissingCat := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{},
		}
		svcMissing := NewService(ctx, qbitMissingCat, &fakeHistoryStore{}, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{EnrichedCategory: "ani-ready"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		_, err := svcMissing.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.ErrorIs(t, err, domain.ErrAnimeProcTargetCategoryNotSet)
	})

	t.Run("rejects overlapping or nested target directory before checks or dir creation", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		nestedCat := filepath.Join(rawDir, "library")
		parentMediaRoot := filepath.Join(base, "anime")
		childRawDir := filepath.Join(parentMediaRoot, "raw", "Frieren")
		readyRoot := filepath.Join(base, "ani-ready")
		nestedUnderTargetDir := filepath.Join(readyRoot, "Frieren", "Season 01", "raw")
		symlinkCat := filepath.Join(base, "ani-ready-link")
		require.NoError(t, os.MkdirAll(childRawDir, 0o750))
		symlinkOK := createTestSymlink(t, parentMediaRoot, symlinkCat)

		plan := sampleRemuxPlan()

		cases := []struct {
			name        string
			srcDir      string
			catDir      string
			dryRun      bool
			needSymlink bool
		}{
			{name: "same dir", srcDir: rawDir, catDir: rawDir},
			{name: "cat inside source", srcDir: rawDir, catDir: nestedCat},
			{name: "source inside catSavePath", srcDir: childRawDir, catDir: parentMediaRoot},
			{name: "source inside targetDir", srcDir: nestedUnderTargetDir, catDir: readyRoot},
			{name: "source inside symlinked catSavePath", srcDir: childRawDir, catDir: symlinkCat, needSymlink: true},
			{name: "dry run rejects reverse overlap", srcDir: childRawDir, catDir: parentMediaRoot, dryRun: true},
		}

		for _, tc := range cases {
			if tc.needSymlink && !symlinkOK {
				continue
			}
			qbit := &fakeTorrentClient{
				downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani", SavePath: tc.srcDir, State: "uploading"}},
				categorySavePath: map[string]string{"ani-ready": tc.catDir},
			}
			history := &fakeHistoryStore{}
			runner := &fakeRemuxRunner{}
			disk := &fakeDiskSpaceChecker{}
			svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, disk, Options{EnrichedCategory: "ani-ready"}, slog.New(slog.NewTextHandler(io.Discard, nil)))

			_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux, DryRun: tc.dryRun})
			require.ErrorIs(t, err, domain.ErrAnimeProcTargetOverlapsSource, tc.name)
			checkCalled, inputs := runner.snapshot()
			require.False(t, checkCalled, tc.name)
			require.Empty(t, inputs, tc.name)
			diskCalled, _, _, _ := disk.snapshot()
			require.False(t, diskCalled, tc.name)
			_, statErr := os.Stat(filepath.Join(tc.catDir, "Frieren", "Season 01"))
			require.ErrorIs(t, statErr, os.ErrNotExist, tc.name)
		}
	})

	t.Run("rejects unavailable mkvmerge before creating target directory or calling disk checker", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		plan := sampleRemuxPlan()

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{}
		runner := &fakeRemuxRunner{checkAvailableErr: errors.New("exec: mkvmerge not found")}
		disk := &fakeDiskSpaceChecker{}
		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, disk, Options{EnrichedCategory: "ani-ready"}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.ErrorIs(t, err, domain.ErrAnimeProcMKVMergeUnavailable)
		checkCalled, inputs := runner.snapshot()
		require.True(t, checkCalled)
		require.Empty(t, inputs)
		diskCalled, _, _, _ := disk.snapshot()
		require.False(t, diskCalled)
		calls, _, _, _, _ := history.snapshot()
		for _, c := range calls {
			require.NotContains(t, c, "SaveAnime")
			require.NotContains(t, c, "StageRemuxCompletion")
		}
		_, statErr := os.Stat(filepath.Join(readyDir, "Frieren"))
		require.ErrorIs(t, statErr, os.ErrNotExist)
	})

	t.Run("rejects insufficient disk space or inodes before creating target directory or starting background", func(t *testing.T) {
		t.Parallel()

		for _, diskErr := range []error{domain.ErrAnimeProcInsufficientDiskSpace, domain.ErrAnimeProcInsufficientInodes} {
			base := t.TempDir()
			rawDir := filepath.Join(base, "ani-raw")
			readyDir := filepath.Join(base, "ani-ready")
			plan := sampleRemuxPlan()
			createSamplePlanSourceFiles(t, rawDir, &plan)

			qbit := &fakeTorrentClient{
				downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani", SavePath: rawDir, State: "uploading"}},
				categorySavePath: map[string]string{"ani-ready": readyDir},
			}
			history := &fakeHistoryStore{}
			runner := &fakeRemuxRunner{}
			disk := &fakeDiskSpaceChecker{err: diskErr}
			svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, disk, Options{EnrichedCategory: "ani-ready"}, slog.New(slog.NewTextHandler(io.Discard, nil)))

			_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
			require.ErrorIs(t, err, diskErr)
			diskCalled, targetDir, reqBytes, reqInodes := disk.snapshot()
			require.True(t, diskCalled)
			require.Equal(t, filepath.Join(readyDir, "Frieren", "Season 01"), targetDir)
			// ep0: 1000 + fonts(300) = 1300; ep1: 2000 + tracks(200+400+600=1200) + fonts(300) = 3500;
			// totalBuild = 4800, maxEp = 3500, 5% = 240, poster = 300, extras = 400+800 = 1200 -> total >= 10040.
			require.Equal(t, uint64(10040), reqBytes)
			require.GreaterOrEqual(t, reqInodes, uint64(6))
			_, inputs := runner.snapshot()
			require.Empty(t, inputs)
			_, saved, updates, eps, replaced := history.snapshot()
			require.Empty(t, saved)
			require.Empty(t, updates)
			require.Empty(t, eps)
			require.Empty(t, replaced)
			_, statErr := os.Stat(filepath.Join(readyDir, "Frieren"))
			require.ErrorIs(t, statErr, os.ErrNotExist)
		}
	})
}

func TestService_ProcessAnime_RemuxDryRun(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	base := t.TempDir()
	rawDir := filepath.Join(base, "ani-raw")
	readyDir := filepath.Join(base, "ani-ready")
	plan := sampleRemuxPlan()

	qbit := &fakeTorrentClient{
		downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
		categorySavePath: map[string]string{"ani-ready": readyDir},
	}
	history := &fakeHistoryStore{}
	runner := &fakeRemuxRunner{checkAvailableErr: errors.New("should not check mkvmerge in dry-run")}
	disk := &fakeDiskSpaceChecker{err: domain.ErrAnimeProcInsufficientDiskSpace}
	svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, disk, Options{
		EnrichedCategory: "ani-ready",
		RemuxTag:         "custom-tag",
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{
		Plan:     plan,
		Strategy: domain.StrategyRemux,
		DryRun:   true,
	})
	require.NoError(t, err)
	require.True(t, res.DryRun)
	require.Equal(t, domain.AnimeProcessStateDryRun, res.State)
	require.Equal(t, domain.StrategyRemux, res.Strategy)
	require.Equal(t, rawDir, res.SourcePath)
	targetDir := filepath.Join(readyDir, "Frieren", "Season 01")
	require.Equal(t, targetDir, res.TargetPath)
	require.Equal(t, "ani-raw", res.TargetCategory)
	require.Equal(t, "custom-tag", res.RemuxTag)
	require.Equal(t, 2, res.BuildEpisodesCount)
	require.Equal(t, 0, res.ReusedEpisodesCount)

	expectedOps := []domain.AnimePlannedFileOp{
		{Kind: "episode", SourcePath: "Frieren TV-1/Specials/Frieren SP00.mkv", TargetPath: filepath.Join(targetDir, "Frieren - S01E00.mkv")},
		{Kind: "episode", SourcePath: "Frieren TV-1/Frieren S1 ep.01.mkv", TargetPath: filepath.Join(targetDir, "Frieren - S01E01.mkv")},
		{Kind: "track", SourcePath: "Frieren TV-1/RUS Sound/[anilibria]/ep01.mka", TargetPath: filepath.Join(targetDir, "Frieren - S01E01.mkv"), Language: "ru", Group: "anilibria"},
		{Kind: "track", SourcePath: "Frieren TV-1/RUS Subs/[Crunchyroll]/ep01_full.ass", TargetPath: filepath.Join(targetDir, "Frieren - S01E01.mkv"), Language: "ru", Group: "Crunchyroll"},
		{Kind: "track", SourcePath: "Frieren TV-1/RUS Subs/[Crunchyroll]/ep01_signs.ass", TargetPath: filepath.Join(targetDir, "Frieren - S01E01.mkv"), Language: "ru", Group: "Crunchyroll"},
		{Kind: "font", SourcePath: "Frieren TV-1/Fonts/font1.ttf", TargetPath: targetDir},
		{Kind: "font", SourcePath: "Frieren TV-1/Fonts/sub/font2.otf", TargetPath: targetDir},
		{Kind: "poster", SourcePath: "Frieren TV-1/a/poster.jpg", TargetPath: filepath.Join(targetDir, "poster.jpg")},
		{Kind: "extra", SourcePath: "Frieren TV-1/OP/intro.mkv", TargetPath: filepath.Join(targetDir, "extras", "intro.mkv")},
		{Kind: "extra", SourcePath: "Frieren TV-1/ED/intro.mkv", TargetPath: filepath.Join(targetDir, "extras", "intro (2).mkv")},
	}
	require.Equal(t, expectedOps, res.Operations)

	checkCalled, inputs := runner.snapshot()
	require.False(t, checkCalled)
	require.Empty(t, inputs)
	diskCalled, _, _, _ := disk.snapshot()
	require.False(t, diskCalled)
	require.Empty(t, qbit.getRenames())
	require.Empty(t, qbit.getCategories())
	require.Empty(t, qbit.getTagCalls())
	_, saved, updates, eps, replaced := history.snapshot()
	require.Empty(t, saved)
	require.Empty(t, updates)
	require.Empty(t, eps)
	require.Empty(t, replaced)
	_, statErr := os.Stat(targetDir)
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestService_ProcessAnime_RemuxBackgroundLifecycleAndTagging(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	base := t.TempDir()
	rawDir := filepath.Join(base, "ani-raw")
	readyDir := filepath.Join(base, "ani-ready")
	plan := sampleRemuxPlan()
	createSamplePlanSourceFiles(t, rawDir, &plan)

	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var startedOnce sync.Once
	var tempSubDirs []string
	var tempMu sync.Mutex

	qbit := &fakeTorrentClient{
		downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
		categorySavePath: map[string]string{"ani-ready": readyDir},
	}
	history := &fakeHistoryStore{}
	runner := &fakeRemuxRunner{
		remuxFn: func(runCtx context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
			tempMu.Lock()
			tempSubDirs = append(tempSubDirs, in.TempSubDir)
			tempMu.Unlock()

			startedOnce.Do(func() {
				close(startedCh)
				select {
				case <-releaseCh:
				case <-runCtx.Done():
				}
			})
			finalPath := filepath.Join(in.TargetDir, in.TargetName)
			writeTestFile(t, finalPath, 2048)
			return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 2048}, nil
		},
	}
	disk := &fakeDiskSpaceChecker{}
	svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, disk, Options{
		EnrichedCategory: "ani-ready",
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.SetScopeCapturer(&staticPresentCapturer{})

	res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
	require.NoError(t, err)
	require.Equal(t, domain.AnimeProcessStateStarted, res.State)
	require.False(t, res.DryRun)
	targetDir := filepath.Join(readyDir, "Frieren", "Season 01")
	require.Equal(t, targetDir, res.TargetPath)
	require.Equal(t, defaultRemuxTag, res.RemuxTag)

	// История уже переведена в processing до возврата ProcessAnime.
	_, saved, _, _, _ := history.snapshot()
	require.Len(t, saved, 1)
	require.Equal(t, string(domain.StatusProcessing), saved[0].ProcessingStatus)
	require.False(t, saved[0].Applied)
	require.Equal(t, string(domain.StrategyRemux), saved[0].Strategy)
	require.Equal(t, string(domain.ModeAuto), saved[0].Mode)
	require.Equal(t, rawDir, saved[0].SavePath)
	require.Equal(t, targetDir, saved[0].TargetPath)
	require.Equal(t, []string{"anilibria"}, saved[0].VoiceGroups)
	require.Equal(t, []string{"Crunchyroll"}, saved[0].SubtitleGroups)
	require.NotEmpty(t, saved[0].PlanJSON)
	require.Equal(t, domain.ComputePlanDigest([]byte(saved[0].PlanJSON)), saved[0].PlanDigest)
	require.NotEmpty(t, saved[0].PlanDigest)

	// Ждём входа воркера в сборку первого эпизода и проверяем блокировку дублирующего запуска.
	select {
	case <-startedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("remux worker did not start before timeout")
	}
	_, dupErr := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
	require.ErrorIs(t, dupErr, domain.ErrAnimeProcAlreadyActive)

	close(releaseCh)
	svc.Wait()

	// Проверяем переданные параметры сборки и зачистку временного каталога субтитров.
	_, inputs := runner.snapshot()
	require.Len(t, inputs, 2)
	require.Equal(t, rawDir, inputs[0].SourceDir)
	require.Equal(t, targetDir, inputs[0].TargetDir)
	require.Equal(t, "Frieren - S01E00.mkv", inputs[0].TargetName)
	require.Equal(t, "Frieren - S01E01.mkv", inputs[1].TargetName)
	require.Equal(t, plan.FontFiles, inputs[1].FontPaths)
	require.Len(t, inputs[1].Tracks, 3)
	require.NotEmpty(t, inputs[0].TempSubDir)
	tempMu.Lock()
	for _, dir := range tempSubDirs {
		_, statErr := os.Stat(dir)
		require.ErrorIs(t, statErr, os.ErrNotExist)
	}
	tempMu.Unlock()

	// Проверяем готовые MKV, постер и extra без .ignore.
	require.FileExists(t, filepath.Join(targetDir, "Frieren - S01E00.mkv"))
	require.FileExists(t, filepath.Join(targetDir, "Frieren - S01E01.mkv"))
	require.FileExists(t, filepath.Join(targetDir, "poster.jpg"))
	require.FileExists(t, filepath.Join(targetDir, "extras", "intro.mkv"))
	require.FileExists(t, filepath.Join(targetDir, "extras", "intro (2).mkv"))
	_, targetIgnoreErr := os.Stat(filepath.Join(targetDir, ".ignore"))
	require.ErrorIs(t, targetIgnoreErr, os.ErrNotExist)
	_, extrasIgnoreErr := os.Stat(filepath.Join(targetDir, "extras", ".ignore"))
	require.ErrorIs(t, extrasIgnoreErr, os.ErrNotExist)

	// В qBittorrent не было RenameFile и SetCategory, но был EnsureTagAndAssign.
	require.Empty(t, qbit.getRenames())
	require.Empty(t, qbit.getCategories())
	require.Equal(t, []string{"zamazano"}, qbit.getTagCalls())

	// История перешла в completed через Stage -> Publish, чекпоинты и реестр внешних файлов сохранены.
	_, _, _, eps, replaced := history.snapshot()
	require.Len(t, eps, 2)
	require.Equal(t, filepath.Join(targetDir, "Frieren - S01E00.mkv"), eps[0].TargetFilePath)
	require.Equal(t, "fp-ep0", eps[0].BuildFingerprint)
	require.Equal(t, int64(2048), eps[0].FileSize)
	require.Len(t, replaced, 5)
	require.Len(t, history.stagedCalls, 1)
	require.Len(t, history.publishCalls, 1)
	require.Equal(t, domain.RemuxTagAssigned, history.publishCalls[0].tag)
	require.Equal(t, string(domain.StatusCompleted), history.anime.ProcessingStatus)
	require.True(t, history.anime.Applied)
	require.Empty(t, history.anime.ProcessingError)
}

func TestService_ProcessAnime_RemuxTagErrorPreservesMKV(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	base := t.TempDir()
	rawDir := filepath.Join(base, "ani-raw")
	readyDir := filepath.Join(base, "ani-ready")
	plan := sampleRemuxPlan()
	createSamplePlanSourceFiles(t, rawDir, &plan)

	qbit := &fakeTorrentClient{
		downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
		categorySavePath: map[string]string{"ani-ready": readyDir},
		tagErr:           errors.New("createTags forbidden"),
	}
	history := &fakeHistoryStore{}
	runner := &fakeRemuxRunner{
		remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
			finalPath := filepath.Join(in.TargetDir, in.TargetName)
			writeTestFile(t, finalPath, 1024)
			return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
		},
	}
	svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
		EnrichedCategory: "ani-ready",
		RemuxTag:         "zamazano",
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.SetScopeCapturer(&staticPresentCapturer{})

	res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
	require.NoError(t, err)
	require.Equal(t, domain.AnimeProcessStateStarted, res.State)
	svc.Wait()

	targetDir := filepath.Join(readyDir, "Frieren", "Season 01")
	require.FileExists(t, filepath.Join(targetDir, "Frieren - S01E00.mkv"))
	require.FileExists(t, filepath.Join(targetDir, "Frieren - S01E01.mkv"))
	require.FileExists(t, filepath.Join(targetDir, "poster.jpg"))
	require.FileExists(t, filepath.Join(targetDir, "extras", "intro.mkv"))

	require.Len(t, history.publishCalls, 1)
	require.Equal(t, domain.RemuxTagNotAssigned, history.publishCalls[0].tag)
	require.Equal(t, string(domain.StatusCompleted), history.anime.ProcessingStatus)
	require.True(t, history.anime.Applied)
	require.NotEmpty(t, history.anime.ProcessingError)
}

func TestService_ProcessAnime_RemuxFailureAndCancellation(t *testing.T) {
	t.Parallel()

	t.Run("marks failed without tag on mkvmerge failure and keeps completed episode checkpoint", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		plan := sampleRemuxPlan()
		createSamplePlanSourceFiles(t, rawDir, &plan)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{}
		var callCount int
		var subDir string
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				callCount++
				subDir = in.TempSubDir
				if callCount == 1 {
					finalPath := filepath.Join(in.TargetDir, in.TargetName)
					writeTestFile(t, finalPath, 1024)
					return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
				}
				return RemuxEpisodeOutput{}, errors.New("mkvmerge exit status 2")
			},
		}
		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		svc.Wait()

		require.Empty(t, qbit.getTagCalls())
		_, _, updates, eps, _ := history.snapshot()
		require.Len(t, eps, 1)
		require.Len(t, updates, 1)
		require.Equal(t, string(domain.StatusFailed), updates[0].status)
		require.False(t, updates[0].applied)
		require.Contains(t, updates[0].errText, "mkvmerge exit status 2")

		_, subDirErr := os.Stat(subDir)
		require.ErrorIs(t, subDirErr, os.ErrNotExist)
		_, posterErr := os.Stat(filepath.Join(readyDir, "Frieren", "Season 01", "poster.jpg"))
		require.ErrorIs(t, posterErr, os.ErrNotExist)
	})

	t.Run("marks failed without tag when application background context is canceled", func(t *testing.T) {
		t.Parallel()

		bgCtx, bgCancel := context.WithCancel(context.Background())
		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		plan := sampleRemuxPlan()
		createSamplePlanSourceFiles(t, rawDir, &plan)

		inRemuxCh := make(chan struct{})
		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{}
		runner := &fakeRemuxRunner{
			remuxFn: func(runCtx context.Context, _ RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				close(inRemuxCh)
				<-runCtx.Done()
				return RemuxEpisodeOutput{}, runCtx.Err()
			},
		}
		svc := NewService(bgCtx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		_, err := svc.ProcessAnime(context.Background(), domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)

		select {
		case <-inRemuxCh:
		case <-time.After(5 * time.Second):
			t.Fatal("remux did not enter before timeout")
		}
		bgCancel()
		svc.Wait()

		require.Empty(t, qbit.getTagCalls())
		_, _, updates, _, _ := history.snapshot()
		require.Len(t, updates, 1)
		require.Equal(t, string(domain.StatusFailed), updates[0].status)
		require.False(t, updates[0].applied)
		require.NotEmpty(t, updates[0].errText)
	})

	t.Run("marks failed without tag when poster copy fails", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		plan := sampleRemuxPlan()
		// Намеренно не создаём файл постера на диске.
		plan.ExtraFiles = nil
		writeTestFile(t, filepath.Join(rawDir, filepath.FromSlash(plan.Episodes[0].VideoSourcePath)), 500)
		writeTestFile(t, filepath.Join(rawDir, filepath.FromSlash(plan.Episodes[1].VideoSourcePath)), 500)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 512)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 512}, nil
			},
		}
		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		svc.Wait()

		require.Empty(t, qbit.getTagCalls())
		_, _, updates, _, _ := history.snapshot()
		require.Len(t, updates, 1)
		require.Equal(t, string(domain.StatusFailed), updates[0].status)
		require.False(t, updates[0].applied)
		require.Contains(t, updates[0].errText, "poster")
	})

	t.Run("marks failed without tag when extra copy fails and releases active slot on SaveAnime error", func(t *testing.T) {
		t.Parallel()

		ctx := context.Background()
		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		plan := sampleRemuxPlan()
		plan.PosterFile = ""
		plan.ExtraFiles = []string{"Frieren TV-1/OP/missing_extra.mkv"}
		writeTestFile(t, filepath.Join(rawDir, filepath.FromSlash(plan.Episodes[0].VideoSourcePath)), 500)
		writeTestFile(t, filepath.Join(rawDir, filepath.FromSlash(plan.Episodes[1].VideoSourcePath)), 500)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		historySaveErr := &fakeHistoryStore{saveErr: errors.New("db locked")}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 512)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 512}, nil
			},
		}
		svcSaveErr := NewService(ctx, qbit, historySaveErr, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		_, err := svcSaveErr.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.Error(t, err)
		require.False(t, svcSaveErr.isActive("h-frieren"))

		history := &fakeHistoryStore{}
		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		_, err = svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		svc.Wait()

		require.Empty(t, qbit.getTagCalls())
		_, _, updates, _, _ := history.snapshot()
		require.Len(t, updates, 1)
		require.Equal(t, string(domain.StatusFailed), updates[0].status)
		require.False(t, updates[0].applied)
		require.Contains(t, updates[0].errText, "extra")
	})
}

func sampleThreeEpisodeRemuxPlan() domain.AnimeEnrichmentPlan {
	plan := sampleRemuxPlan()
	plan.Episodes[0].BuildFingerprint = ""
	plan.Episodes[1].BuildFingerprint = ""
	plan.Episodes = append(plan.Episodes, domain.AnimeEpisodePlan{
		EpisodeNumber:   2,
		EpisodeCode:     "E02",
		VideoSourcePath: "Frieren TV-1/Frieren S1 ep.02.mkv",
		BaseTargetName:  "Frieren - S01E02",
		RemuxTargetName: "Frieren - S01E02.mkv",
		FlatVideoTarget: "Frieren - S01E02.mkv",
		Tracks: []domain.AnimeEpisodeTrackPlan{
			{
				Kind:           domain.AnimeTrackKindAudio,
				Group:          "anilibria",
				Language:       "ru",
				SourcePath:     "Frieren TV-1/RUS Sound/[anilibria]/ep02.mka",
				FlatTargetName: "Frieren - S01E02.ru.anilibria.mka",
			},
		},
	})
	return plan
}

func TestService_RemuxFingerprintMatchesAnimeAnalysis(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	base := t.TempDir()
	rawDir := filepath.Join(base, "ani-raw")
	readyDir := filepath.Join(base, "ani-ready")
	plan := sampleRemuxPlan()
	plan.Episodes[0].BuildFingerprint = ""
	plan.Episodes[1].BuildFingerprint = ""
	// Передаём шрифты в несортированном порядке, чтобы проверить сортировку как в animeanalysis.
	plan.FontFiles = []string{"Frieren TV-1/Fonts/z.otf", "Frieren TV-1/Fonts/a.ttf"}
	createSamplePlanSourceFiles(t, rawDir, &plan)

	expectedEP0 := domain.BuildEpisodeFingerprint(
		"Frieren - S01E00.mkv",
		plan.Episodes[0].VideoSourcePath,
		plan.Episodes[0].Tracks,
		plan.FontFiles,
	)
	expectedEP1 := domain.BuildEpisodeFingerprint(
		"Frieren - S01E01.mkv",
		plan.Episodes[1].VideoSourcePath,
		plan.Episodes[1].Tracks,
		plan.FontFiles,
	)

	qbit := &fakeTorrentClient{
		downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
		categorySavePath: map[string]string{"ani-ready": readyDir},
	}
	history := &fakeHistoryStore{}
	runner := &fakeRemuxRunner{
		remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
			finalPath := filepath.Join(in.TargetDir, in.TargetName)
			writeTestFile(t, finalPath, 1024)
			return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
		},
	}
	svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
		EnrichedCategory: "ani-ready",
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
	require.NoError(t, err)
	svc.Wait()

	_, _, _, eps, _ := history.snapshot()
	require.Len(t, eps, 2)
	require.Equal(t, expectedEP0, eps[0].BuildFingerprint)
	require.Equal(t, expectedEP1, eps[1].BuildFingerprint)
}

func TestService_ProcessAnime_RemuxCheckpointReuseAndSpaceRecalculation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	base := t.TempDir()
	rawDir := filepath.Join(base, "ani-raw")
	readyDir := filepath.Join(base, "ani-ready")
	targetDir := filepath.Join(readyDir, "Frieren", "Season 01")
	plan := sampleThreeEpisodeRemuxPlan()
	createSamplePlanSourceFiles(t, rawDir, &plan)

	ep0Target := filepath.Join(targetDir, "Frieren - S01E00.mkv")
	ep1Target := filepath.Join(targetDir, "Frieren - S01E01.mkv")
	ep2Target := filepath.Join(targetDir, "Frieren - S01E02.mkv")
	writeTestFile(t, ep0Target, 2222)
	writeTestFile(t, ep1Target, 3333)

	ep0FP := domain.BuildEpisodeFingerprint("Frieren - S01E00.mkv", plan.Episodes[0].VideoSourcePath, plan.Episodes[0].Tracks, plan.FontFiles)
	ep1FP := domain.BuildEpisodeFingerprint("Frieren - S01E01.mkv", plan.Episodes[1].VideoSourcePath, plan.Episodes[1].Tracks, plan.FontFiles)

	qbit := &fakeTorrentClient{
		downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
		categorySavePath: map[string]string{"ani-ready": readyDir},
	}
	history := &fakeHistoryStore{
		checkpoint: &domain.AnimeRemuxCheckpoint{
			TorrentHash:      "h-frieren",
			ProcessingStatus: domain.StatusFailed,
			TargetPath:       targetDir,
			CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
				{
					EpisodeNumber:    0,
					TargetName:       "Frieren - S01E00.mkv",
					TargetFilePath:   ep0Target,
					VideoPath:        plan.Episodes[0].VideoSourcePath,
					FontPaths:        append([]string(nil), plan.FontFiles...),
					BuildFingerprint: ep0FP,
					FileSize:         2222,
				},
				{
					EpisodeNumber:    1,
					TargetName:       "Frieren - S01E01.mkv",
					TargetFilePath:   ep1Target,
					VideoPath:        plan.Episodes[1].VideoSourcePath,
					BuildFingerprint: ep1FP,
					FileSize:         3333,
				},
			},
		},
	}
	checker := &fakeArtifactChecker{
		statuses: map[string]domain.RemuxFileStatus{
			filepath.Clean(ep0Target): domain.RemuxFileIntact,
			filepath.Clean(ep1Target): domain.RemuxFileIntact,
		},
	}
	disk := &fakeDiskSpaceChecker{}
	runner := &fakeRemuxRunner{
		remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
			finalPath := filepath.Join(in.TargetDir, in.TargetName)
			writeTestFile(t, finalPath, 4444)
			return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 4444}, nil
		},
	}
	svc := NewService(ctx, qbit, history, runner, checker, disk, Options{
		EnrichedCategory: "ani-ready",
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.SetScopeCapturer(&staticPresentCapturer{})

	// DryRun показывает переиспользуемые и пересобираемые эпизоды и дорожки без мутаций.
	dryRes, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux, DryRun: true})
	require.NoError(t, err)
	require.Equal(t, domain.AnimeProcessStateDryRun, dryRes.State)
	require.Equal(t, 2, dryRes.ReusedEpisodesCount)
	require.Equal(t, 1, dryRes.BuildEpisodesCount)
	require.Equal(t, []artifactCheckCall{
		{path: ep0Target, expectedSize: 2222},
		{path: ep1Target, expectedSize: 3333},
	}, checker.snapshotCalls())

	for _, op := range dryRes.Operations {
		switch {
		case op.Kind == opKindEpisode && (op.TargetPath == ep0Target || op.TargetPath == ep1Target):
			require.True(t, op.ReuseReady, "expected episode %s to be ReuseReady", op.TargetPath)
		case op.Kind == opKindTrack && op.TargetPath == ep1Target:
			require.True(t, op.ReuseReady, "expected track for reused episode %s to be ReuseReady", op.TargetPath)
		case (op.Kind == opKindEpisode || op.Kind == opKindTrack) && op.TargetPath == ep2Target:
			require.False(t, op.ReuseReady, "expected episode 2 op to require build")
		}
	}
	diskCalled, _, _, _ := disk.snapshot()
	require.False(t, diskCalled)
	checkCalled, inputs := runner.snapshot()
	require.False(t, checkCalled)
	require.Empty(t, inputs)

	// Обычный запуск проверяет место только под ep2 + poster + extras, пересобирает только ep2 и сохраняет полный реестр артефактов.
	res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
	require.NoError(t, err)
	require.Equal(t, domain.AnimeProcessStateStarted, res.State)
	require.Equal(t, 2, res.ReusedEpisodesCount)
	require.Equal(t, 1, res.BuildEpisodesCount)
	svc.Wait()

	// ep2: video(3000) + track(200) + fonts(300) = 3500;
	// totalBuild=3500, maxEp=3500, 5%=175, poster=300, extras=400+800=1200 -> 8675;
	// inodes: base(4) + 1 episode(ep2) + poster(1) + extras(2) = 8.
	diskCalled, _, reqBytes, reqInodes := disk.snapshot()
	require.True(t, diskCalled)
	require.Equal(t, uint64(8675), reqBytes)
	require.Equal(t, uint64(8), reqInodes)

	_, inputs = runner.snapshot()
	require.Len(t, inputs, 1)
	require.Equal(t, "Frieren - S01E02.mkv", inputs[0].TargetName)

	_, _, _, eps, replaced := history.snapshot()
	require.Len(t, eps, 1)
	require.Equal(t, 2, eps[0].EpisodeNumber)
	require.Len(t, history.stagedCalls, 1)
	require.Len(t, history.publishCalls, 1)
	require.Equal(t, domain.RemuxTagAssigned, history.publishCalls[0].tag)
	require.Len(t, replaced, 6)
	require.Equal(t, ep0Target, replaced[0].FilePath)
	require.Equal(t, ep1Target, replaced[1].FilePath)
	require.Equal(t, ep2Target, replaced[2].FilePath)
	require.Equal(t, filepath.Join(targetDir, "poster.jpg"), replaced[3].FilePath)
	require.Equal(t, filepath.Join(targetDir, "extras", "intro.mkv"), replaced[4].FilePath)
	require.Equal(t, filepath.Join(targetDir, "extras", "intro (2).mkv"), replaced[5].FilePath)
	require.Equal(t, []string{"zamazano"}, qbit.getTagCalls())
}

func TestService_ProcessAnime_RemuxRebuildOnMismatchOrCorruption(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("rebuilds episode when fingerprint changed", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		targetDir := filepath.Join(readyDir, "Frieren", "Season 01")
		plan := sampleRemuxPlan()
		plan.Episodes[0].BuildFingerprint = "fp-ep0-v2"
		createSamplePlanSourceFiles(t, rawDir, &plan)
		ep0Target := filepath.Join(targetDir, "Frieren - S01E00.mkv")
		ep1Target := filepath.Join(targetDir, "Frieren - S01E01.mkv")
		writeTestFile(t, ep0Target, 1111)
		writeTestFile(t, ep1Target, 2222)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{
			checkpoint: &domain.AnimeRemuxCheckpoint{
				TorrentHash:      "h-frieren",
				ProcessingStatus: domain.StatusFailed,
				TargetPath:       targetDir,
				CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
					{EpisodeNumber: 0, TargetName: "Frieren - S01E00.mkv", TargetFilePath: ep0Target, BuildFingerprint: "fp-ep0-v1", FileSize: 1111},
					{EpisodeNumber: 1, TargetName: "Frieren - S01E01.mkv", TargetFilePath: ep1Target, BuildFingerprint: "fp-ep1", FileSize: 2222},
				},
			},
		}
		checker := &fakeArtifactChecker{
			statuses: map[string]domain.RemuxFileStatus{
				filepath.Clean(ep0Target): domain.RemuxFileIntact,
				filepath.Clean(ep1Target): domain.RemuxFileIntact,
			},
		}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 3333)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 3333}, nil
			},
		}
		svc := NewService(ctx, qbit, history, runner, checker, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		require.Equal(t, 1, res.ReusedEpisodesCount)
		require.Equal(t, 1, res.BuildEpisodesCount)
		svc.Wait()

		_, inputs := runner.snapshot()
		require.Len(t, inputs, 1)
		require.Equal(t, "Frieren - S01E00.mkv", inputs[0].TargetName)
		_, _, _, eps, _ := history.snapshot()
		require.Len(t, eps, 1)
		require.Equal(t, "fp-ep0-v2", eps[0].BuildFingerprint)
		require.Equal(t, int64(3333), eps[0].FileSize)
	})

	t.Run("rebuilds episode when target path changed in qBittorrent category", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		oldReadyDir := filepath.Join(base, "ani-ready-old")
		newReadyDir := filepath.Join(base, "ani-ready-new")
		plan := sampleRemuxPlan()
		createSamplePlanSourceFiles(t, rawDir, &plan)
		oldEp0Target := filepath.Join(oldReadyDir, "Frieren", "Season 01", "Frieren - S01E00.mkv")
		writeTestFile(t, oldEp0Target, 1111)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": newReadyDir},
		}
		history := &fakeHistoryStore{
			checkpoint: &domain.AnimeRemuxCheckpoint{
				TorrentHash:      "h-frieren",
				ProcessingStatus: domain.StatusFailed,
				TargetPath:       filepath.Join(oldReadyDir, "Frieren", "Season 01"),
				CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
					{EpisodeNumber: 0, TargetName: "Frieren - S01E00.mkv", TargetFilePath: oldEp0Target, BuildFingerprint: "fp-ep0", FileSize: 1111},
				},
			},
		}
		checker := &fakeArtifactChecker{
			statuses: map[string]domain.RemuxFileStatus{
				filepath.Clean(oldEp0Target): domain.RemuxFileIntact,
			},
		}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 2048)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 2048}, nil
			},
		}
		svc := NewService(ctx, qbit, history, runner, checker, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		require.Equal(t, 0, res.ReusedEpisodesCount)
		require.Equal(t, 2, res.BuildEpisodesCount)
		svc.Wait()

		_, inputs := runner.snapshot()
		require.Len(t, inputs, 2)
		require.Equal(t, filepath.Join(newReadyDir, "Frieren", "Season 01"), inputs[0].TargetDir)
	})

	t.Run("rebuilds episode when existing MKV is missing, corrupted, or check returns error", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name   string
			status domain.RemuxFileStatus
			err    error
		}{
			{name: "missing", status: domain.RemuxFileMissing},
			{name: "corrupted", status: domain.RemuxFileCorrupted},
			{name: "check error", err: errors.New("io error")},
		} {
			base := t.TempDir()
			rawDir := filepath.Join(base, "ani-raw")
			readyDir := filepath.Join(base, "ani-ready")
			targetDir := filepath.Join(readyDir, "Frieren", "Season 01")
			plan := sampleRemuxPlan()
			createSamplePlanSourceFiles(t, rawDir, &plan)
			ep0Target := filepath.Join(targetDir, "Frieren - S01E00.mkv")
			ep1Target := filepath.Join(targetDir, "Frieren - S01E01.mkv")

			qbit := &fakeTorrentClient{
				downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
				categorySavePath: map[string]string{"ani-ready": readyDir},
			}
			history := &fakeHistoryStore{
				checkpoint: &domain.AnimeRemuxCheckpoint{
					TorrentHash:      "h-frieren",
					ProcessingStatus: domain.StatusFailed,
					TargetPath:       targetDir,
					CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
						{EpisodeNumber: 0, TargetName: "Frieren - S01E00.mkv", TargetFilePath: ep0Target, BuildFingerprint: "fp-ep0", FileSize: 1111},
						{EpisodeNumber: 1, TargetName: "Frieren - S01E01.mkv", TargetFilePath: ep1Target, BuildFingerprint: "fp-ep1", FileSize: 2222},
					},
				},
			}
			checker := &fakeArtifactChecker{
				checkFn: func(_ context.Context, path string, _ int64) (domain.RemuxFileStatus, error) {
					if filepath.Clean(path) == filepath.Clean(ep1Target) {
						return domain.RemuxFileIntact, nil
					}
					return tc.status, tc.err
				},
			}
			runner := &fakeRemuxRunner{
				remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
					finalPath := filepath.Join(in.TargetDir, in.TargetName)
					writeTestFile(t, finalPath, 5555)
					return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 5555}, nil
				},
			}
			svc := NewService(ctx, qbit, history, runner, checker, &fakeDiskSpaceChecker{}, Options{
				EnrichedCategory: "ani-ready",
			}, slog.New(slog.NewTextHandler(io.Discard, nil)))

			res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
			require.NoError(t, err, tc.name)
			require.Equal(t, 1, res.ReusedEpisodesCount, tc.name)
			require.Equal(t, 1, res.BuildEpisodesCount, tc.name)
			svc.Wait()

			_, inputs := runner.snapshot()
			require.Len(t, inputs, 1, tc.name)
			require.Equal(t, "Frieren - S01E00.mkv", inputs[0].TargetName, tc.name)
		}
	})
	t.Run("rebuilds all episodes when artifact checker is nil", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		targetDir := filepath.Join(readyDir, "Frieren", "Season 01")
		plan := sampleRemuxPlan()
		createSamplePlanSourceFiles(t, rawDir, &plan)
		ep0Target := filepath.Join(targetDir, "Frieren - S01E00.mkv")
		writeTestFile(t, ep0Target, 1111)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{
			checkpoint: &domain.AnimeRemuxCheckpoint{
				TorrentHash:      "h-frieren",
				ProcessingStatus: domain.StatusFailed,
				TargetPath:       targetDir,
				CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
					{EpisodeNumber: 0, TargetName: "Frieren - S01E00.mkv", TargetFilePath: ep0Target, BuildFingerprint: "fp-ep0", FileSize: 1111},
				},
			},
		}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 2048)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 2048}, nil
			},
		}
		svc := NewService(ctx, qbit, history, runner, nil, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		t.Cleanup(svc.Wait)

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		require.Equal(t, 0, res.ReusedEpisodesCount)
		require.Equal(t, 2, res.BuildEpisodesCount)
		svc.Wait()

		_, inputs := runner.snapshot()
		require.Len(t, inputs, 2)
	})
}

func TestService_RetryAnimeRemux(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("rejects when no saved retry plan exists", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name    string
			history *fakeHistoryStore
		}{
			{
				name:    "sql ErrNoRows",
				history: &fakeHistoryStore{getAnimeErr: sql.ErrNoRows},
			},
			{
				name:    "nil anime",
				history: &fakeHistoryStore{anime: nil},
			},
			{
				name:    "empty PlanJSON",
				history: &fakeHistoryStore{anime: &domain.Anime{TorrentHash: "h-frieren", Strategy: string(domain.StrategyRemux), PlanJSON: "  "}},
			},
			{
				name:    "invalid PlanJSON",
				history: &fakeHistoryStore{anime: &domain.Anime{TorrentHash: "h-frieren", Strategy: string(domain.StrategyRemux), PlanJSON: "{broken"}},
			},
			{
				name: "flat_rename strategy",
				history: &fakeHistoryStore{anime: &domain.Anime{
					TorrentHash: "h-frieren",
					Strategy:    string(domain.StrategyFlatRename),
					PlanJSON:    `{"TorrentHash":"h-frieren","Title":"Frieren","SeasonCode":"S01","Episodes":[{"EpisodeNumber":1,"VideoSourcePath":"01.mkv"}]}`,
				}},
			},
		}

		for _, tc := range cases {
			qbit := &fakeTorrentClient{}
			runner := &fakeRemuxRunner{}
			svc := NewService(ctx, qbit, tc.history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
				EnrichedCategory: "ani-ready",
			}, slog.New(slog.NewTextHandler(io.Discard, nil)))

			_, err := svc.RetryAnimeRemux(ctx, "h-frieren")
			require.ErrorIs(t, err, domain.ErrAnimeProcNoRetryPlan, tc.name)
			checkCalled, inputs := runner.snapshot()
			require.False(t, checkCalled, tc.name)
			require.Empty(t, inputs, tc.name)
			require.Empty(t, qbit.getTagCalls(), tc.name)
		}
	})

	t.Run("rejects active remux job with ErrAnimeProcAlreadyActive", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		plan := sampleRemuxPlan()
		createSamplePlanSourceFiles(t, rawDir, &plan)

		startedCh := make(chan struct{})
		releaseCh := make(chan struct{})
		var once sync.Once

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{}
		runner := &fakeRemuxRunner{
			remuxFn: func(runCtx context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				once.Do(func() {
					close(startedCh)
					select {
					case <-releaseCh:
					case <-runCtx.Done():
					}
				})
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 1024)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
			},
		}
		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		t.Cleanup(svc.Wait)

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		select {
		case <-startedCh:
		case <-time.After(5 * time.Second):
			t.Fatal("remux worker did not start before timeout")
		}

		_, retryErr := svc.RetryAnimeRemux(ctx, "h-frieren")
		require.ErrorIs(t, retryErr, domain.ErrAnimeProcAlreadyActive)

		close(releaseCh)
		svc.Wait()
	})

	t.Run("retries failed remux from saved plan and reuses intact episodes", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		targetDir := filepath.Join(readyDir, "Frieren", "Season 01")
		plan := sampleRemuxPlan()
		plan.Mode = domain.ModeManual
		plan.Episodes[0].BuildFingerprint = ""
		plan.Episodes[1].BuildFingerprint = ""
		createSamplePlanSourceFiles(t, rawDir, &plan)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{}
		checker := &fakeArtifactChecker{
			checkFn: func(_ context.Context, path string, expectedSize int64) (domain.RemuxFileStatus, error) {
				info, statErr := os.Stat(path)
				if statErr != nil {
					return domain.RemuxFileMissing, nil
				}
				if expectedSize > 0 && info.Size() != expectedSize {
					return domain.RemuxFileCorrupted, nil
				}
				return domain.RemuxFileIntact, nil
			},
		}
		disk := &fakeDiskSpaceChecker{}

		var attempt int
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				attempt++
				if attempt == 2 {
					return RemuxEpisodeOutput{}, errors.New("mkvmerge temporary write failure")
				}
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 1500)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1500}, nil
			},
		}
		svc := NewService(ctx, qbit, history, runner, checker, disk, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&staticPresentCapturer{})

		// Первый запуск падает на втором эпизоде.
		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		svc.Wait()
		require.Equal(t, string(domain.StatusFailed), history.anime.ProcessingStatus)

		// Прямой retry поднимает план из PlanJSON, переиспользует ep0 и собирает только ep1 + постер + extra.
		retryRes, err := svc.RetryAnimeRemux(ctx, "h-frieren")
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateStarted, retryRes.State)
		require.Equal(t, 1, retryRes.ReusedEpisodesCount)
		require.Equal(t, 1, retryRes.BuildEpisodesCount)
		svc.Wait()

		_, inputs := runner.snapshot()
		require.Len(t, inputs, 3) // ep0 (attempt 1) + ep1 failed (attempt 2) + ep1 retry (attempt 3)
		require.Equal(t, "Frieren - S01E01.mkv", inputs[2].TargetName)

		_, _, reqBytes, reqInodes := disk.snapshot()
		// На retry считается место только под ep1 (2000 + 1200 + 300 = 3500) + max(3500) + 5%(175) + poster(300) + extras(1200) = 8675.
		require.Equal(t, uint64(8675), reqBytes)
		require.Equal(t, uint64(8), reqInodes)

		_, _, updates, _, replaced := history.snapshot()
		require.Len(t, updates, 1)
		require.Equal(t, string(domain.StatusFailed), updates[0].status)
		require.Len(t, history.publishCalls, 1)
		require.Equal(t, domain.RemuxTagAssigned, history.publishCalls[0].tag)
		require.Equal(t, string(domain.StatusCompleted), history.anime.ProcessingStatus)
		require.True(t, history.anime.Applied)
		require.Equal(t, string(domain.ModeManual), history.anime.Mode)
		require.Equal(t, domain.ComputePlanDigest([]byte(history.anime.PlanJSON)), history.anime.PlanDigest)
		require.NotEmpty(t, history.anime.PlanDigest)
		require.Equal(t, []string{"zamazano"}, qbit.getTagCalls())
		require.Len(t, replaced, 5)
		require.Equal(t, filepath.Join(targetDir, "Frieren - S01E00.mkv"), replaced[0].FilePath)
		require.Equal(t, filepath.Join(targetDir, "Frieren - S01E01.mkv"), replaced[1].FilePath)
	})
}

func TestService_RecoverStaleProcessing(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("recovers stale processing anime and preserves episode checkpoints for retry", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		readyDir := filepath.Join(base, "ani-ready")
		targetDir := filepath.Join(readyDir, "Frieren", "Season 01")
		plan := sampleRemuxPlan()
		planBytes, err := json.Marshal(plan)
		require.NoError(t, err)

		history := &fakeHistoryStore{
			anime: &domain.Anime{
				ID:               "id-1",
				TorrentHash:      "h-frieren",
				Title:            "Frieren",
				Season:           1,
				Strategy:         string(domain.StrategyRemux),
				ProcessingStatus: string(domain.StatusProcessing),
				PlanJSON:         string(planBytes),
				TargetPath:       targetDir,
			},
			checkpoint: &domain.AnimeRemuxCheckpoint{
				TorrentHash:      "h-frieren",
				ProcessingStatus: domain.StatusProcessing,
				TargetPath:       targetDir,
				CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
					{EpisodeNumber: 0, TargetName: "Frieren - S01E00.mkv", TargetFilePath: filepath.Join(targetDir, "Frieren - S01E00.mkv"), BuildFingerprint: "fp-ep0", FileSize: 1024},
				},
			},
		}
		svc := NewService(ctx, &fakeTorrentClient{}, history, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		recovered, err := svc.RecoverStaleProcessing(ctx)
		require.NoError(t, err)
		require.Equal(t, int64(1), recovered)
		require.Equal(t, string(domain.StatusFailed), history.anime.ProcessingStatus)
		require.False(t, history.anime.Applied)
		require.Len(t, history.checkpoint.CompletedEpisodes, 1)
	})

	t.Run("propagates error and rejects nil history store", func(t *testing.T) {
		t.Parallel()

		svcNil := NewService(ctx, nil, nil, nil, nil, nil, Options{}, nil)
		_, err := svcNil.RecoverStaleProcessing(ctx)
		require.Error(t, err)

		historyErr := &fakeHistoryStore{recoverErr: errors.New("sqlite busy")}
		svcErr := NewService(ctx, nil, historyErr, nil, nil, nil, Options{}, nil)
		_, err = svcErr.RecoverStaleProcessing(ctx)
		require.ErrorContains(t, err, "sqlite busy")
	})
}

type blockingMoveTorrentClient struct {
	fakeTorrentClient
}

func (*blockingMoveTorrentClient) GetDownload(ctx context.Context, _ string) (TorrentDownload, error) {
	<-ctx.Done()
	return TorrentDownload{}, fmt.Errorf("%w: %w", domain.ErrAnimeProcQBittorrentUnavailable, ctx.Err())
}

func TestService_FlatRenameCollisionsAndOrdering(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	t.Run("avoids colliding with existing unmoved poster and keeps existing extra in place", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		plan := domain.AnimeEnrichmentPlan{
			TorrentHash:     "h-collide",
			Title:           "Show",
			SeasonCode:      "S01",
			DefaultStrategy: domain.StrategyFlatRename,
			PosterFile:      "Show/art/poster.jpg",
			ExtraFiles: []string{
				"Show/bonus/NCOP.mkv",
				"Show/extras/NCOP.mkv",
			},
			Episodes: []domain.AnimeEpisodePlan{
				{
					EpisodeNumber:   1,
					EpisodeCode:     "E01",
					VideoSourcePath: "Show/ep01.mkv",
					BaseTargetName:  "Show - S01E01",
					FlatVideoTarget: "Show - S01E01.mkv",
				},
			},
			Snapshot: domain.InputSnapshot{
				Files: []domain.InputSnapshotFile{
					{Path: "Show/ep01.mkv", Size: 100},
					{Path: "Show/art/poster.jpg", Size: 10},
					{Path: "Show/poster.jpg", Size: 20},
					{Path: "Show/bonus/NCOP.mkv", Size: 30},
					{Path: "Show/extras/NCOP.mkv", Size: 40},
				},
			},
		}

		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{
				Hash:     "h-collide",
				Category: "ani-raw",
				SavePath: rawDir,
			}},
		}
		history := &fakeHistoryStore{}
		svc := NewService(ctx, qbit, history, nil, nil, nil, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&staticPresentCapturer{})

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyFlatRename})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateCompleted, res.State)

		var posterOp, bonusOp, existingExtraOp domain.AnimePlannedFileOp
		for _, op := range res.Operations {
			switch op.SourcePath {
			case "Show/art/poster.jpg":
				posterOp = op
			case "Show/bonus/NCOP.mkv":
				bonusOp = op
			case "Show/extras/NCOP.mkv":
				existingExtraOp = op
			}
		}
		require.Equal(t, "Show/poster (2).jpg", posterOp.TargetPath)
		require.Equal(t, "Show/extras/NCOP.mkv", existingExtraOp.TargetPath)
		require.Equal(t, "Show/extras/NCOP (2).mkv", bonusOp.TargetPath)
	})

	t.Run("AutoTMM rejects missing target category path before mutating qbittorrent", func(t *testing.T) {
		t.Parallel()

		rawDir := filepath.Join(t.TempDir(), "ani-raw")
		plan := domain.AnimeEnrichmentPlan{
			TorrentHash:     "h-atm",
			Title:           "Show",
			SeasonCode:      "S01",
			DefaultStrategy: domain.StrategyFlatRename,
			Episodes: []domain.AnimeEpisodePlan{
				{
					EpisodeNumber:   1,
					EpisodeCode:     "E01",
					VideoSourcePath: "Show/ep01.mkv",
					FlatVideoTarget: "Show - S01E01.mkv",
				},
			},
		}

		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{
				Hash:     "h-atm",
				Category: "ani-raw",
				SavePath: rawDir,
				AutoTMM:  true,
			}},
			categoryErr: domain.ErrAnimeProcTargetCategoryNotSet,
		}
		svc := NewService(ctx, qbit, &fakeHistoryStore{}, nil, nil, nil, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrAnimeProcTargetCategoryNotSet)
		require.Empty(t, qbit.renames)
		require.Empty(t, qbit.categories)
	})

	t.Run("waitForTorrentMove timeout does not report qbittorrent unavailable", func(t *testing.T) {
		t.Parallel()

		rawDir := filepath.Join(t.TempDir(), "ani-raw")
		readyDir := filepath.Join(t.TempDir(), "ani-ready")
		svc := NewService(ctx, &blockingMoveTorrentClient{}, &fakeHistoryStore{}, nil, nil, nil, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.moveWaitTimeout = 20 * time.Millisecond
		svc.movePollInterval = 5 * time.Millisecond

		err := svc.waitForTorrentMove(ctx, "h-move", rawDir, readyDir)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NotErrorIs(t, err, domain.ErrAnimeProcQBittorrentUnavailable)
	})
}

func TestOrderRenameStepsBreaksChains(t *testing.T) {
	t.Parallel()

	steps := []domain.ApplyExecutedStep{
		{Kind: domain.ApplyStepKindRename, SourcePath: "Show/a.mkv", TargetPath: "Show/b.mkv"},
		{Kind: domain.ApplyStepKindRename, SourcePath: "Show/b.mkv", TargetPath: "Show/c.mkv"},
	}
	ordered := orderRenameSteps(steps)
	require.Len(t, ordered, 2)
	require.Equal(t, "Show/b.mkv", ordered[0].SourcePath)
	require.Equal(t, "Show/a.mkv", ordered[1].SourcePath)
}

func TestService_ProcessAnime_UniformSanitizationBetweenAnalysisFlatRenameAndRemux(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	base := t.TempDir()
	rawDir := filepath.Join(base, "ani-raw")
	readyDir := filepath.Join(base, "ani-ready")

	remuxName, ok := mediaparse.FormatAnimeRemuxTargetName("Re:Zero", "1", "1")
	require.True(t, ok)
	require.Equal(t, "Re Zero - S01E01.mkv", remuxName)

	flatTrackName, ok := mediaparse.FormatAnimeTrackTargetName("Re:Zero", "1", "1", "ru", "Ani:Team", ".ass")
	require.True(t, ok)
	require.Equal(t, "Re Zero - S01E01.ru.Ani Team.ass", flatTrackName)

	plan := domain.AnimeEnrichmentPlan{
		TorrentHash:     "h-rezero",
		Title:           "Re:Zero",
		SeasonCode:      "S01",
		DefaultStrategy: domain.StrategyRemux,
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber:   1,
				EpisodeCode:     "E01",
				VideoSourcePath: "ReZero/01.mkv",
				BaseTargetName:  "Re Zero - S01E01",
				RemuxTargetName: remuxName,
				FlatVideoTarget: remuxName,
				Tracks: []domain.AnimeEpisodeTrackPlan{
					{
						Kind:           domain.AnimeTrackKindSubtitles,
						Group:          "Ani:Team",
						Language:       "ru",
						SourcePath:     "ReZero/Subs/01.ass",
						FlatTargetName: flatTrackName,
					},
				},
			},
		},
	}
	expectedFP := domain.BuildEpisodeFingerprint(remuxName, "ReZero/01.mkv", plan.Episodes[0].Tracks, nil)
	writeTestFile(t, filepath.Join(rawDir, "ReZero", "01.mkv"), 1000)
	writeTestFile(t, filepath.Join(rawDir, "ReZero", "Subs", "01.ass"), 100)

	// flat_rename uses exact sanitized targets from mediaparse/domain.
	qbitFlat := &fakeTorrentClient{
		downloads:        []TorrentDownload{{Hash: "h-rezero", Category: "ani-raw", SavePath: rawDir}},
		categorySavePath: map[string]string{"ani-ready": readyDir},
	}
	svcFlat := newTestService(qbitFlat, &fakeHistoryStore{}, Options{EnrichedCategory: "ani-ready"})
	flatRes, err := svcFlat.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyFlatRename})
	require.NoError(t, err)
	require.Equal(t, "ReZero/Re Zero - S01E01.mkv", flatRes.Operations[0].TargetPath)
	require.Equal(t, "ReZero/Re Zero - S01E01.ru.Ani Team.ass", flatRes.Operations[1].TargetPath)

	// remux uses identical sanitized folder, filename and BuildEpisodeFingerprint.
	qbitRemux := &fakeTorrentClient{
		downloads:        []TorrentDownload{{Hash: "h-rezero", Category: "ani-raw", SavePath: rawDir}},
		categorySavePath: map[string]string{"ani-ready": readyDir},
	}
	historyRemux := &fakeHistoryStore{}
	runnerRemux := &fakeRemuxRunner{
		remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
			finalPath := filepath.Join(in.TargetDir, in.TargetName)
			writeTestFile(t, finalPath, 1100)
			return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1100}, nil
		},
	}
	svcRemux := NewService(ctx, qbitRemux, historyRemux, runnerRemux, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
		EnrichedCategory: "ani-ready",
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	remuxRes, err := svcRemux.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
	require.NoError(t, err)
	require.Equal(t, filepath.Join(readyDir, "Re Zero", "Season 01"), remuxRes.TargetPath)
	svcRemux.Wait()

	_, _, _, eps, _ := historyRemux.snapshot()
	require.Len(t, eps, 1)
	require.Equal(t, "Re Zero - S01E01.mkv", eps[0].TargetName)
	require.Equal(t, filepath.Join(readyDir, "Re Zero", "Season 01", "Re Zero - S01E01.mkv"), eps[0].TargetFilePath)
	require.Equal(t, expectedFP, eps[0].BuildFingerprint)
}

func TestService_ProcessAnime_RemuxSharedSeasonProtectionAndAssetReuse(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("rejects overlapping episode or extra paths via active reservation, DB ownership, and untracked disk files", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		targetDir := filepath.Join(readyDir, "Frieren", "Season 01")

		plan1 := sampleRemuxPlan()
		plan1.TorrentHash = "h-1"
		plan1.PosterFile = ""
		plan1.ExtraFiles = nil
		createSamplePlanSourceFiles(t, rawDir, &plan1)

		plan2 := sampleRemuxPlan()
		plan2.TorrentHash = "h-2"
		plan2.PosterFile = ""
		plan2.ExtraFiles = nil

		// 1. Active in-memory reservation conflict between hash1 and hash2.
		started := make(chan struct{})
		release := make(chan struct{})
		runner1 := &fakeRemuxRunner{
			remuxFn: func(runCtx context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				if in.TargetName == "Frieren - S01E00.mkv" {
					close(started)
					select {
					case <-release:
					case <-runCtx.Done():
						return RemuxEpisodeOutput{}, runCtx.Err()
					}
				}
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 1024)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
			},
		}
		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{
				{Hash: "h-1", Category: "ani-raw", SavePath: rawDir, State: "uploading"},
				{Hash: "h-2", Category: "ani-raw", SavePath: rawDir, State: "uploading"},
			},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{}
		svc := NewService(ctx, qbit, history, runner1, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan1, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("first remux worker did not start before timeout")
		}

		_, err = svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan2, Strategy: domain.StrategyRemux})
		require.ErrorIs(t, err, domain.ErrAnimeProcTargetPathConflict)

		close(release)
		svc.Wait()

		// 2. DB foreign ownership conflict (after h-1 completed, h-2 still rejected even if file was deleted or present).
		_, err = svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan2, Strategy: domain.StrategyRemux})
		require.ErrorIs(t, err, domain.ErrAnimeProcTargetPathConflict)

		// 3. Foreign extra path conflict in DB.
		planExtra := domain.AnimeEnrichmentPlan{
			TorrentHash:     "h-3",
			Title:           "Frieren",
			SeasonCode:      "S01",
			DefaultStrategy: domain.StrategyRemux,
			ExtraFiles:      []string{"Frieren TV-1/OP/intro.mkv"},
			Episodes: []domain.AnimeEpisodePlan{
				{EpisodeNumber: 9, EpisodeCode: "E09", VideoSourcePath: "Frieren TV-1/Frieren S1 ep.01.mkv", RemuxTargetName: "Frieren - S01E09.mkv"},
			},
		}
		createSamplePlanSourceFiles(t, rawDir, &planExtra)
		writeTestFile(t, filepath.Join(rawDir, "Frieren TV-1", "OP", "intro.mkv"), 400)
		historyWithForeignExtra := &fakeHistoryStore{
			foreignOwners: map[string]string{
				filepath.Join(targetDir, "extras", "intro.mkv"): "h-other",
			},
		}
		svcExtra := NewService(ctx, &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-3", Category: "ani-raw", SavePath: rawDir}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}, historyWithForeignExtra, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		_, err = svcExtra.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: planExtra, Strategy: domain.StrategyRemux})
		require.ErrorIs(t, err, domain.ErrAnimeProcTargetPathConflict)

		// 4. Untracked file on disk at episode path without history ownership.
		untrackedEp := filepath.Join(targetDir, "Frieren - S01E09.mkv")
		writeTestFile(t, untrackedEp, 999)
		svcUntracked := NewService(ctx, &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-4", Category: "ani-raw", SavePath: rawDir}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}, &fakeHistoryStore{}, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		planEpOnly := planExtra
		planEpOnly.TorrentHash = "h-4"
		planEpOnly.ExtraFiles = nil
		_, err = svcUntracked.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: planEpOnly, Strategy: domain.StrategyRemux})
		require.ErrorIs(t, err, domain.ErrAnimeProcTargetPathConflict)
		require.Equal(t, int64(999), func() int64 {
			info, stErr := os.Stat(untrackedEp)
			require.NoError(t, stErr)
			return info.Size()
		}())
	})

	t.Run("skips shared season poster with warning without overwriting or recording it for second download", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		targetDir := filepath.Join(readyDir, "Frieren", "Season 01")
		existingPoster := filepath.Join(targetDir, "poster.jpg")
		require.NoError(t, os.MkdirAll(targetDir, 0o750))
		require.NoError(t, os.WriteFile(existingPoster, []byte("first-download-poster"), 0o600))

		plan2 := domain.AnimeEnrichmentPlan{
			TorrentHash:     "h-part2",
			Title:           "Frieren",
			SeasonCode:      "S01",
			DefaultStrategy: domain.StrategyRemux,
			PosterFile:      "Part2/poster.png",
			ExtraFiles:      []string{"Part2/PV.mkv"},
			Episodes: []domain.AnimeEpisodePlan{
				{
					EpisodeNumber:   13,
					EpisodeCode:     "E13",
					VideoSourcePath: "Part2/13.mkv",
					RemuxTargetName: "Frieren - S01E13.mkv",
				},
			},
		}
		writeTestFile(t, filepath.Join(rawDir, "Part2", "13.mkv"), 2000)
		writeTestFile(t, filepath.Join(rawDir, "Part2", "poster.png"), 500)
		writeTestFile(t, filepath.Join(rawDir, "Part2", "PV.mkv"), 300)

		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-part2", Category: "ani-raw", SavePath: rawDir}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		history := &fakeHistoryStore{
			foreignOwners: map[string]string{
				existingPoster: "h-part1",
			},
		}
		disk := &fakeDiskSpaceChecker{}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 2048)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 2048}, nil
			},
		}
		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, disk, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&staticPresentCapturer{})

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan2, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateStarted, res.State)
		require.Len(t, res.Warnings, 1)
		require.Contains(t, res.Warnings[0], "Постер")
		for _, op := range res.Operations {
			require.NotEqual(t, opKindPoster, op.Kind)
		}
		svc.Wait()

		// Existing poster.jpg preserved, poster.png not created.
		//nolint:gosec // G304: тестовый файл в t.TempDir()
		gotPoster, err := os.ReadFile(existingPoster)
		require.NoError(t, err)
		require.Equal(t, []byte("first-download-poster"), gotPoster)
		_, pngErr := os.Stat(filepath.Join(targetDir, "poster.png"))
		require.ErrorIs(t, pngErr, os.ErrNotExist)

		// Disk space excluded skipped poster: ep13(2000) + max(2000) + 5%(100) + extra(300) = 4400; inodes = 4 + 1 + 1 = 6.
		_, _, reqBytes, reqInodes := disk.snapshot()
		require.Equal(t, uint64(4400), reqBytes)
		require.Equal(t, uint64(6), reqInodes)

		// External artifacts only contain episode + extra (NOT foreign poster).
		_, _, _, _, replaced := history.snapshot()
		require.Len(t, replaced, 2)
		for _, art := range replaced {
			require.NotEqual(t, domain.ArtifactRemuxPoster, art.Kind)
		}
		require.Len(t, history.stagedCalls, 1)
		require.False(t, history.stagedCalls[0].Fact.Summary.HasPoster)
		require.Contains(t, history.stagedCalls[0].Fact.Steps, "skipped shared poster "+filepath.Join(targetDir, "poster.png"))
	})

	t.Run("retry reuses intact registered poster and extra and excludes them from copy and space check", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		targetDir := filepath.Join(readyDir, "Frieren", "Season 01")
		plan := sampleRemuxPlan()
		createSamplePlanSourceFiles(t, rawDir, &plan)

		ep0Target := filepath.Join(targetDir, "Frieren - S01E00.mkv")
		ep1Target := filepath.Join(targetDir, "Frieren - S01E01.mkv")
		posterTarget := filepath.Join(targetDir, "poster.jpg")
		extra1Target := filepath.Join(targetDir, "extras", "intro.mkv")
		extra2Target := filepath.Join(targetDir, "extras", "intro (2).mkv")

		writeTestFile(t, ep0Target, 1111)
		require.NoError(t, copyFileAtomic(ctx, filepath.Join(rawDir, plan.PosterFile), posterTarget))
		require.NoError(t, copyFileAtomic(ctx, filepath.Join(rawDir, plan.ExtraFiles[0]), extra1Target))
		// extra2 is intentionally missing on disk so only extra2 needs copying.

		posterInfo, err := os.Lstat(posterTarget)
		require.NoError(t, err)
		extra1Info, err := os.Lstat(extra1Target)
		require.NoError(t, err)
		posterModTime := posterInfo.ModTime()
		extra1ModTime := extra1Info.ModTime()

		ep0FP := domain.BuildEpisodeFingerprint("Frieren - S01E00.mkv", plan.Episodes[0].VideoSourcePath, plan.Episodes[0].Tracks, plan.FontFiles)
		plan.Episodes[0].BuildFingerprint = ep0FP
		plan.Episodes[1].BuildFingerprint = ""
		history := &fakeHistoryStore{
			checkpoint: &domain.AnimeRemuxCheckpoint{
				TorrentHash:      "h-frieren",
				ProcessingStatus: domain.StatusFailed,
				TargetPath:       targetDir,
				CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
					{EpisodeNumber: 0, TargetName: "Frieren - S01E00.mkv", TargetFilePath: ep0Target, BuildFingerprint: ep0FP, FileSize: 1111},
				},
			},
			artifactsByHash: map[string][]domain.ExternalArtifact{
				"h-frieren": {
					{
						ContentType: domain.CategoryAnime,
						TorrentHash: "h-frieren",
						Kind:        domain.ArtifactRemuxPoster,
						FilePath:    posterTarget,
						SourcePath:  plan.PosterFile,
						Identity:    fileIdentityFromInfo(posterInfo),
					},
					{
						ContentType: domain.CategoryAnime,
						TorrentHash: "h-frieren",
						Kind:        domain.ArtifactRemuxExtra,
						FilePath:    extra1Target,
						SourcePath:  plan.ExtraFiles[0],
						Identity:    fileIdentityFromInfo(extra1Info),
					},
				},
			},
		}
		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		checker := &fakeArtifactChecker{
			statuses: map[string]domain.RemuxFileStatus{
				filepath.Clean(ep0Target): domain.RemuxFileIntact,
			},
		}
		disk := &fakeDiskSpaceChecker{}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 2048)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 2048}, nil
			},
		}
		svc := NewService(ctx, qbit, history, runner, checker, disk, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&staticPresentCapturer{})

		// DryRun shows ReuseReady on poster and extra1, false on extra2.
		dryRes, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux, DryRun: true})
		require.NoError(t, err)
		for _, op := range dryRes.Operations {
			switch op.TargetPath {
			case posterTarget, extra1Target:
				require.True(t, op.ReuseReady, "expected %s to be ReuseReady", op.TargetPath)
			case extra2Target:
				require.False(t, op.ReuseReady, "expected %s not to be ReuseReady", op.TargetPath)
			}
		}

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateStarted, res.State)
		svc.Wait()

		// ep1 build = 2000 + 1000 + 200 + 300 = 3500; total=3500, max=3500, 5%=175, only extra2(800) -> 7975;
		// inodes: base(4) + ep1(1) + extra2(1) = 6 (poster & extra1 excluded).
		_, _, reqBytes, reqInodes := disk.snapshot()
		require.Equal(t, uint64(7975), reqBytes)
		require.Equal(t, uint64(6), reqInodes)

		// poster and extra1 were not re-copied (modtimes unchanged).
		posterAfter, err := os.Lstat(posterTarget)
		require.NoError(t, err)
		require.Equal(t, posterModTime, posterAfter.ModTime())
		extra1After, err := os.Lstat(extra1Target)
		require.NoError(t, err)
		require.Equal(t, extra1ModTime, extra1After.ModTime())
		require.FileExists(t, extra2Target)

		// All 5 artifacts (ep0, ep1, poster, extra1, extra2) are preserved in final registry.
		_, _, _, _, replaced := history.snapshot()
		require.Len(t, replaced, 5)
		require.Equal(t, []string{
			ep0Target,
			ep1Target,
			posterTarget,
			extra1Target,
			extra2Target,
		}, []string{
			replaced[0].FilePath,
			replaced[1].FilePath,
			replaced[2].FilePath,
			replaced[3].FilePath,
			replaced[4].FilePath,
		})
	})
}

type fakeScopeCleaner struct {
	mu     sync.Mutex
	scopes []domain.HistoryScope
	err    error
}

func (f *fakeScopeCleaner) Cleanup(_ context.Context, scope *domain.HistoryScope) ([]domain.HistoryStep, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if scope != nil {
		cp := *scope
		cp.Paths = append([]domain.HistoryPath(nil), scope.Paths...)
		cp.PrivateDirs = append([]string(nil), scope.PrivateDirs...)
		f.scopes = append(f.scopes, cp)
	}
	if f.err != nil {
		return nil, f.err
	}
	return nil, nil
}

func (f *fakeScopeCleaner) snapshot() []domain.HistoryScope {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.HistoryScope(nil), f.scopes...)
}

func TestService_Remux_SupersededArtifactsCleanup(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("warns in DryRun and cleans superseded episode, poster, and extra after remux publication without blocking on cleanup error", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		writeTestFile(t, filepath.Join(rawDir, "Frieren TV-1", "Frieren S1 ep.01.mkv"), 2000)

		oldDir := filepath.Join(readyDir, "Old Title", "Season 01")
		oldEp1 := filepath.Join(oldDir, "Old Title - S01E01.mkv")
		oldEp2 := filepath.Join(oldDir, "Old Title - S01E02.mkv")
		oldPoster := filepath.Join(oldDir, "poster.jpg")
		oldExtra := filepath.Join(oldDir, "extras", "NCOP.mkv")
		foreignShared := filepath.Join(oldDir, "Old Title - S01E99.mkv")
		for _, p := range []string{oldEp1, oldEp2, oldPoster, oldExtra, foreignShared} {
			writeTestFile(t, p, 512)
		}

		plan := domain.AnimeEnrichmentPlan{
			TorrentHash:            "h-remux-sup",
			Title:                  "New Title",
			SeasonCode:             "S02",
			DefaultStrategy:        domain.StrategyRemux,
			SelectedStrategy:       domain.StrategyRemux,
			SelectedVoiceGroups:    []string{"anilibria"},
			SelectedSubtitleGroups: []string{"Cafesubs"},
			Episodes: []domain.AnimeEpisodePlan{
				{
					EpisodeNumber:   1,
					EpisodeCode:     "E01",
					VideoSourcePath: "Frieren TV-1/Frieren S1 ep.01.mkv",
					RemuxTargetName: "New Title - S02E01.mkv",
				},
			},
		}

		oldEp1Info, err := os.Stat(oldEp1)
		require.NoError(t, err)
		oldEp2Info, err := os.Stat(oldEp2)
		require.NoError(t, err)
		oldPosterInfo, err := os.Stat(oldPoster)
		require.NoError(t, err)
		oldExtraInfo, err := os.Stat(oldExtra)
		require.NoError(t, err)
		foreignInfo, err := os.Stat(foreignShared)
		require.NoError(t, err)

		// Also include a checkpoint-only episode with no external_files entry; it must NOT be added to SupersededScopes.
		checkpointOnlyEp := filepath.Join(oldDir, "Old Title - S01E03.mkv")
		writeTestFile(t, checkpointOnlyEp, 512)

		history := &fakeHistoryStore{
			checkpoint: &domain.AnimeRemuxCheckpoint{
				TorrentHash:      "h-remux-sup",
				ProcessingStatus: domain.StatusFailed,
				TargetPath:       oldDir,
				CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
					{EpisodeNumber: 1, TargetName: "Old Title - S01E01.mkv", TargetFilePath: oldEp1, FileSize: 512},
					{EpisodeNumber: 2, TargetName: "Old Title - S01E02.mkv", TargetFilePath: oldEp2, FileSize: 512},
					{EpisodeNumber: 3, TargetName: "Old Title - S01E03.mkv", TargetFilePath: checkpointOnlyEp, FileSize: 512},
				},
			},
			artifactsByHash: map[string][]domain.ExternalArtifact{
				"h-remux-sup": {
					{ContentType: domain.CategoryAnime, TorrentHash: "h-remux-sup", Kind: domain.ArtifactRemuxEpisode, FilePath: oldEp1, Identity: fileIdentityFromInfo(oldEp1Info)},
					{ContentType: domain.CategoryAnime, TorrentHash: "h-remux-sup", Kind: domain.ArtifactRemuxEpisode, FilePath: oldEp2, Identity: fileIdentityFromInfo(oldEp2Info)},
					{ContentType: domain.CategoryAnime, TorrentHash: "h-remux-sup", Kind: domain.ArtifactRemuxPoster, FilePath: oldPoster, Identity: fileIdentityFromInfo(oldPosterInfo)},
					{ContentType: domain.CategoryAnime, TorrentHash: "h-remux-sup", Kind: domain.ArtifactRemuxExtra, FilePath: oldExtra, Identity: fileIdentityFromInfo(oldExtraInfo)},
					{ContentType: domain.CategoryAnime, TorrentHash: "h-remux-sup", Kind: domain.ArtifactRemuxEpisode, FilePath: foreignShared, Identity: fileIdentityFromInfo(foreignInfo)},
				},
			},
			foreignOwners: map[string]string{
				foreignShared: "h-other",
			},
		}
		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-remux-sup", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
			categorySavePath: map[string]string{"ani-ready": readyDir},
		}
		runner := &fakeRemuxRunner{
			remuxFn: func(_ context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
				finalPath := filepath.Join(in.TargetDir, in.TargetName)
				writeTestFile(t, finalPath, 1024)
				return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
			},
		}
		cleaner := &fakeScopeCleaner{err: errors.New("cleanup permission error")}
		svc := NewService(ctx, qbit, history, runner, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&staticPresentCapturer{})
		svc.SetScopeCleaner(cleaner)

		dryRes, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux, DryRun: true})
		require.NoError(t, err)
		require.NotEmpty(t, dryRes.Warnings)
		joinedWarn := strings.Join(dryRes.Warnings, "\n")
		require.Contains(t, joinedWarn, "Old Title - S01E01.mkv")
		require.Contains(t, joinedWarn, "Old Title - S01E02.mkv")
		require.Contains(t, joinedWarn, "poster.jpg")
		require.Contains(t, joinedWarn, "NCOP.mkv")
		require.NotContains(t, joinedWarn, "Old Title - S01E99.mkv")
		require.NotContains(t, joinedWarn, "Old Title - S01E03.mkv")
		require.Empty(t, cleaner.snapshot())

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateStarted, res.State)
		svc.Wait()

		// Even with cleanup error, remux still publishes completed status!
		require.NotEmpty(t, history.publishCalls)
		cleanedScopes := cleaner.snapshot()
		require.Len(t, cleanedScopes, 1)
		require.Equal(t, readyDir, cleanedScopes[0].Root)
		var cleanedPaths []string
		for _, p := range cleanedScopes[0].Paths {
			cleanedPaths = append(cleanedPaths, p.Path)
			require.False(t, p.Identity.IsZero())
		}
		require.ElementsMatch(t, []string{oldEp1, oldEp2, oldPoster, oldExtra}, cleanedPaths)
	})

	t.Run("warns in DryRun and cleans superseded remux files when switching to flat_rename", func(t *testing.T) {
		t.Parallel()

		base := t.TempDir()
		rawDir := filepath.Join(base, "ani-raw")
		readyDir := filepath.Join(base, "ani-ready")
		writeTestFile(t, filepath.Join(rawDir, "Frieren TV-1", "Frieren S1 ep.01.mkv"), 2000)

		oldDir := filepath.Join(readyDir, "Frieren", "Season 01")
		oldEp1 := filepath.Join(oldDir, "Frieren - S01E01.mkv")
		writeTestFile(t, oldEp1, 512)

		plan := domain.AnimeEnrichmentPlan{
			TorrentHash:      "h-flat-sup",
			Title:            "Frieren",
			SeasonCode:       "S01",
			DefaultStrategy:  domain.StrategyFlatRename,
			SelectedStrategy: domain.StrategyFlatRename,
			Episodes: []domain.AnimeEpisodePlan{
				{
					EpisodeNumber:   1,
					EpisodeCode:     "E01",
					VideoSourcePath: "Frieren TV-1/Frieren S1 ep.01.mkv",
					FlatVideoTarget: "Frieren - S01E01.mkv",
				},
			},
		}
		oldEp1Info, err := os.Stat(oldEp1)
		require.NoError(t, err)
		history := &fakeHistoryStore{
			checkpoint: &domain.AnimeRemuxCheckpoint{
				TorrentHash:      "h-flat-sup",
				ProcessingStatus: domain.StatusFailed,
				TargetPath:       oldDir,
				CompletedEpisodes: []domain.AnimeCompletedEpisodeRecord{
					{EpisodeNumber: 1, TargetName: "Frieren - S01E01.mkv", TargetFilePath: oldEp1, FileSize: 512},
				},
			},
			artifactsByHash: map[string][]domain.ExternalArtifact{
				"h-flat-sup": {
					{ContentType: domain.CategoryAnime, TorrentHash: "h-flat-sup", Kind: domain.ArtifactRemuxEpisode, FilePath: oldEp1, Identity: fileIdentityFromInfo(oldEp1Info)},
				},
			},
		}
		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "h-flat-sup", Category: "ani-raw", SavePath: rawDir, State: "uploading"}},
		}
		cleaner := &fakeScopeCleaner{}
		svc := NewService(ctx, qbit, history, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&staticPresentCapturer{})
		svc.SetScopeCleaner(cleaner)

		dryRes, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyFlatRename, DryRun: true})
		require.NoError(t, err)
		require.Contains(t, strings.Join(dryRes.Warnings, "\n"), "Frieren - S01E01.mkv")
		require.Empty(t, cleaner.snapshot())

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyFlatRename})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateCompleted, res.State)
		scopes := cleaner.snapshot()
		require.Len(t, scopes, 1)
		require.Len(t, scopes[0].Paths, 1)
		require.Equal(t, oldEp1, scopes[0].Paths[0].Path)
	})
}

func TestComputeIgnoreSubdirs_IsolatesNestedExtrasWithoutRootExtrasIgnore(t *testing.T) {
	t.Parallel()

	subdirs := computeIgnoreSubdirs("Show", []string{
		"Show/extras/root_bonus.mka",
		"Show/extras/[DisabledGroup]/NCOP.mka",
		"Show/Extras/[OtherGroup]/sub/NCED.ass",
		"Show/RUS Sound/[DisabledGroup]/01.mka",
	}, []string{
		"Show/Fonts/Main.ttf",
	})

	require.Equal(t, []string{
		"Extras/[OtherGroup]",
		"Fonts",
		"RUS Sound",
		"extras/[DisabledGroup]",
	}, subdirs)
}

type redownloadTestGuard struct {
	mu    sync.Mutex
	locks []string
}

func (g *redownloadTestGuard) Lock(_ context.Context, hash string) (func(), error) {
	g.mu.Lock()
	g.locks = append(g.locks, hash)
	g.mu.Unlock()
	return func() {}, nil
}

func (g *redownloadTestGuard) snapshot() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.locks...)
}

type redownloadTestStageChecker struct{}

func (redownloadTestStageChecker) CheckStagedArtifacts(context.Context, *domain.RemuxCompletion) (RemuxStageCheckOutcome, string, error) {
	return RemuxStageCheckOK, "", nil
}

func TestService_RedownloadFlatRenameAndRemux(t *testing.T) {
	t.Run("in-place flat_rename skips SetCategory, replaces hash and cleans superseded scopes", func(t *testing.T) {
		ctx := t.Context()
		mediaDir := t.TempDir()
		oldScope := domain.HistoryScope{Root: mediaDir, PrivateDirs: []string{filepath.Join(mediaDir, "Old [1-8]")}}
		plan := sampleFlatPlan()
		plan.TorrentHash = "z-new"
		plan.ReplaceHistory = &domain.HistoryReplaceTarget{
			Key:              domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-old"},
			OldHash:          "a-old",
			ExpectedRevision: "rev-1",
		}
		history := &fakeHistoryStore{replaceSuperseded: []domain.HistoryScope{oldScope}}
		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "z-new", Category: "ani-ready", SavePath: mediaDir, State: "stoppedUP", AutoTMM: true}},
		}
		guard := &redownloadTestGuard{}
		cleaner := &fakeScopeCleaner{}
		svc := NewService(ctx, qbit, history, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&staticPresentCapturer{})
		svc.SetScopeCleaner(cleaner)
		svc.SetMutationGuard(guard)

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyFlatRename})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateCompleted, res.State)
		require.Equal(t, "a-old", res.HistoryID)
		require.Empty(t, qbit.getCategories())
		require.Equal(t, 1, history.replaceFlatCalls)
		require.Equal(t, []string{"a-old", "z-new"}, guard.snapshot())
		require.Len(t, cleaner.snapshot(), 1)
		require.NotContains(t, history.savedAnime[0].PlanJSON, "replace_history")
	})

	t.Run("in-place flat_rename rejects already completed hash", func(t *testing.T) {
		ctx := t.Context()
		mediaDir := t.TempDir()
		plan := sampleFlatPlan()
		plan.TorrentHash = "done-a"
		history := &fakeHistoryStore{completedHashes: map[string]bool{"done-a": true}}
		qbit := &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "done-a", Category: "ani-ready", SavePath: mediaDir, State: "stoppedUP"}},
		}
		svc := newTestService(qbit, history, Options{EnrichedCategory: "ani-ready"})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyFlatRename})
		require.ErrorIs(t, err, domain.ErrApplyCategoryMismatch)
		require.Empty(t, qbit.getRenames())
	})

	t.Run("redownload remux reuses unchanged ep1, rebuilds size-changed ep2, ignores OldHash ownership conflict and stages ReplaceHistory", func(t *testing.T) {
		ctx := t.Context()
		rawDir := t.TempDir()
		mediaDir := t.TempDir()
		ep1Target := filepath.Join(mediaDir, "Frieren", "Season 01", "Frieren - S01E01.mkv")
		ep2Target := filepath.Join(mediaDir, "Frieren", "Season 01", "Frieren - S01E02.mkv")
		require.NoError(t, os.MkdirAll(filepath.Dir(ep1Target), 0o750))
		require.NoError(t, os.WriteFile(ep1Target, []byte("ep1"), 0o600))
		require.NoError(t, os.WriteFile(ep2Target, []byte("ep2"), 0o600))

		oldPlan := domain.AnimeEnrichmentPlan{
			TorrentHash:      "a-old",
			Title:            "Frieren",
			SeasonCode:       "S01",
			SelectedStrategy: domain.StrategyRemux,
			Episodes: []domain.AnimeEpisodePlan{
				{
					EpisodeNumber: 1, EpisodeCode: "E01", VideoSourcePath: "Frieren [1-2]/Frieren - 01.mkv",
					BaseTargetName: "Frieren - S01E01", RemuxTargetName: "Frieren - S01E01.mkv",
				},
				{
					EpisodeNumber: 2, EpisodeCode: "E02", VideoSourcePath: "Frieren [1-2]/Frieren - 02.mkv",
					BaseTargetName: "Frieren - S01E02", RemuxTargetName: "Frieren - S01E02.mkv",
				},
			},
			Snapshot: domain.BuildInputSnapshot("a-old", []domain.InputSnapshotFile{
				{Path: "Frieren [1-2]/Frieren - 01.mkv", Size: 1000},
				{Path: "Frieren [1-2]/Frieren - 02.mkv", Size: 1000},
			}, "p1", "c1"),
		}
		oldPlanJSON, err := json.Marshal(oldPlan)
		require.NoError(t, err)

		replaceTarget := &domain.HistoryReplaceTarget{
			Key:              domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-id"},
			OldHash:          "a-old",
			ExpectedRevision: "rev-1",
		}
		newPlan := oldPlan
		newPlan.TorrentHash = "z-new"
		newPlan.ReplaceHistory = replaceTarget
		newPlan.Episodes = []domain.AnimeEpisodePlan{
			{
				EpisodeNumber: 1, EpisodeCode: "E01", VideoSourcePath: "Frieren [1-2] v2/Frieren - 01.mkv",
				BaseTargetName: "Frieren - S01E01", RemuxTargetName: "Frieren - S01E01.mkv",
			},
			{
				EpisodeNumber: 2, EpisodeCode: "E02", VideoSourcePath: "Frieren [1-2] v2/Frieren - 02.mkv",
				BaseTargetName: "Frieren - S01E02", RemuxTargetName: "Frieren - S01E02.mkv",
			},
		}
		newPlan.Snapshot = domain.BuildInputSnapshot("z-new", []domain.InputSnapshotFile{
			{Path: "Frieren [1-2] v2/Frieren - 01.mkv", Size: 1000},
			{Path: "Frieren [1-2] v2/Frieren - 02.mkv", Size: 1200}, // changed source size!
		}, "p1", "c1")

		history := &fakeHistoryStore{
			animeByHash: map[string]*domain.Anime{
				"a-old": {TorrentHash: "a-old", PlanJSON: string(oldPlanJSON)},
			},
			artifactsByHash: map[string][]domain.ExternalArtifact{
				"a-old": {
					{ContentType: domain.CategoryAnime, TorrentHash: "a-old", Kind: domain.ArtifactRemuxEpisode, FilePath: ep1Target, Identity: domain.FileIdentity{Size: 3}},
					{ContentType: domain.CategoryAnime, TorrentHash: "a-old", Kind: domain.ArtifactRemuxEpisode, FilePath: ep2Target, Identity: domain.FileIdentity{Size: 3}},
				},
			},
			foreignOwners: map[string]string{
				ep1Target: "a-old",
				ep2Target: "a-old",
			},
		}
		checker := &fakeArtifactChecker{
			statuses: map[string]domain.RemuxFileStatus{
				ep1Target: domain.RemuxFileIntact,
				ep2Target: domain.RemuxFileIntact,
			},
		}
		runner := &fakeRemuxRunner{}
		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "z-new", Category: "ani-raw", SavePath: rawDir, State: "stoppedUP"}},
			categorySavePath: map[string]string{"ani-ready": mediaDir},
		}
		guard := &redownloadTestGuard{}
		svc := NewService(ctx, qbit, history, runner, checker, &fakeDiskSpaceChecker{}, Options{
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&staticPresentCapturer{})
		svc.SetMutationGuard(guard)

		res, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: newPlan, Strategy: domain.StrategyRemux})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateStarted, res.State)
		require.Equal(t, 1, res.ReusedEpisodesCount)
		require.Equal(t, 1, res.BuildEpisodesCount)
		svc.Wait()

		history.mu.Lock()
		require.Len(t, history.stagedCalls, 1)
		require.Equal(t, replaceTarget, history.stagedCalls[0].ReplaceHistory)
		history.mu.Unlock()

		runner.mu.Lock()
		require.Len(t, runner.inputs, 1)
		require.Equal(t, "Frieren - S01E02.mkv", runner.inputs[0].TargetName)
		runner.mu.Unlock()
		require.Equal(t, []string{"a-old", "z-new"}, guard.snapshot())
	})

	t.Run("redownload remux blocks when source directory overlaps target category", func(t *testing.T) {
		ctx := t.Context()
		mediaDir := t.TempDir()
		plan := sampleFlatPlan()
		plan.TorrentHash = "z-ov"
		qbit := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "z-ov", Category: "ani-ready", SavePath: mediaDir, State: "stoppedUP"}},
			categorySavePath: map[string]string{"ani-ready": mediaDir},
		}
		svc := newTestService(qbit, &fakeHistoryStore{}, Options{EnrichedCategory: "ani-ready"})

		_, err := svc.ProcessAnime(ctx, domain.AnimeProcessRequest{Plan: plan, Strategy: domain.StrategyRemux})
		require.ErrorIs(t, err, domain.ErrAnimeProcTargetOverlapsSource)
	})

	t.Run("RecoverRemuxFinalizations locks old and new hash pair when ReplaceHistory is present", func(t *testing.T) {
		ctx := t.Context()
		staged := &domain.RemuxCompletion{
			ID:          "stage-1",
			TorrentHash: "z-new",
			Tag:         "zamazano",
			ReplaceHistory: &domain.HistoryReplaceTarget{
				Key:              domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-id"},
				OldHash:          "a-old",
				ExpectedRevision: "rev-1",
			},
		}
		history := &fakeHistoryStore{
			staged:       staged,
			publishedKey: domain.HistoryKey{ContentType: domain.CategoryAnime, ID: "a-id"},
		}
		guard := &redownloadTestGuard{}
		svc := NewService(ctx, &fakeTorrentClient{
			downloads: []TorrentDownload{{Hash: "z-new", Tags: []string{"zamazano"}}},
		}, history, &fakeRemuxRunner{}, &fakeArtifactChecker{}, &fakeDiskSpaceChecker{}, Options{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetRemuxStageChecker(redownloadTestStageChecker{})
		svc.SetMutationGuard(guard)

		done, err := svc.recoverStageWithLock(ctx, staged)
		require.NoError(t, err)
		require.True(t, done)
		require.Equal(t, []string{"a-old", "z-new"}, guard.snapshot())
	})
}

type hookAnimeTorrentClient struct {
	*fakeTorrentClient
	onRename func(ctx context.Context, call int) error
	calls    int
}

func (h *hookAnimeTorrentClient) RenameFile(ctx context.Context, hash, oldPath, newPath string) error {
	h.calls++
	if h.onRename != nil {
		if err := h.onRename(ctx, h.calls); err != nil {
			return err
		}
	}
	return h.fakeTorrentClient.RenameFile(ctx, hash, oldPath, newPath)
}

type presentScopeCapturer struct{}

func (*presentScopeCapturer) Capture(_ context.Context, scope *domain.HistoryScope) (domain.HistoryPathEvidenceSet, error) {
	items := make([]domain.HistoryPathEvidence, 0, len(scope.Paths))
	for i := range scope.Paths {
		p := scope.Paths[i]
		items = append(items, domain.HistoryPathEvidence{
			Path:     p.Path,
			Kind:     p.Kind,
			State:    domain.HistoryPathPresent,
			Identity: domain.FileIdentity{DeviceID: 1, Inode: uint64(i + 1), Size: 0, ModTimeUnixNano: 1},
		})
	}
	return domain.HistoryPathEvidenceSet{Root: scope.Root, Items: items}, nil
}

func TestService_FlatRenameDetachedFromRequestContext(t *testing.T) {
	t.Run("canceling request context mid-rename finishes flat_rename and saves history", func(t *testing.T) {
		rawDir := filepath.Join(t.TempDir(), "ani-raw")
		baseTC := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir}},
			categorySavePath: map[string]string{"ani-ready": rawDir},
		}
		history := &fakeHistoryStore{}
		reqCtx, cancelReq := context.WithCancel(t.Context())
		defer cancelReq()

		tc := &hookAnimeTorrentClient{
			fakeTorrentClient: baseTC,
			onRename: func(ctx context.Context, call int) error {
				if call == 1 {
					cancelReq()
				}
				return ctx.Err()
			},
		}
		svc := NewService(t.Context(), tc, history, nil, nil, nil, Options{
			PendingCategory:  "ani-raw",
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.SetScopeCapturer(&presentScopeCapturer{})

		res, err := svc.ProcessAnime(reqCtx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.NoError(t, err)
		require.Equal(t, domain.AnimeProcessStateCompleted, res.State)
		require.Len(t, baseTC.categories, 1)
		require.Len(t, history.savedAnime, 1)
		_, ignoreErr := os.Stat(filepath.Join(rawDir, "Frieren TV-1", "Fonts", ".ignore"))
		require.NoError(t, ignoreErr)
	})

	t.Run("canceling lifecycle context stops remaining flat_rename steps", func(t *testing.T) {
		rawDir := filepath.Join(t.TempDir(), "ani-raw")
		baseTC := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir}},
			categorySavePath: map[string]string{"ani-ready": rawDir},
		}
		history := &fakeHistoryStore{}
		bgCtx, cancelBG := context.WithCancel(t.Context())
		defer cancelBG()

		tc := &hookAnimeTorrentClient{
			fakeTorrentClient: baseTC,
			onRename: func(ctx context.Context, call int) error {
				if call == 1 {
					cancelBG()
					return nil
				}
				return ctx.Err()
			},
		}
		svc := NewService(bgCtx, tc, history, nil, nil, nil, Options{
			PendingCategory:  "ani-raw",
			EnrichedCategory: "ani-ready",
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		_, err := svc.ProcessAnime(t.Context(), domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.ErrorIs(t, err, domain.ErrApplyPartialExecution)
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, baseTC.categories)
		require.Empty(t, history.savedAnime)
	})

	t.Run("already canceled request context aborts before any rename", func(t *testing.T) {
		rawDir := filepath.Join(t.TempDir(), "ani-raw")
		baseTC := &fakeTorrentClient{
			downloads:        []TorrentDownload{{Hash: "h-frieren", Category: "ani-raw", SavePath: rawDir}},
			categorySavePath: map[string]string{"ani-ready": rawDir},
		}
		history := &fakeHistoryStore{}
		reqCtx, cancelReq := context.WithCancel(t.Context())
		cancelReq()

		svc := newTestService(baseTC, history, Options{
			PendingCategory:  "ani-raw",
			EnrichedCategory: "ani-ready",
		})
		_, err := svc.ProcessAnime(reqCtx, domain.AnimeProcessRequest{
			Plan:     sampleFlatPlan(),
			Strategy: domain.StrategyFlatRename,
		})
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, baseTC.renames)
		require.Empty(t, history.savedAnime)
	})
}

const (
	queueTestHash1       = "h-queue-1"
	queueTestHash2       = "h-queue-2"
	queueTestShowA       = "ShowA"
	queueTestShowB       = "ShowB"
	queueTestCategoryRaw = "ani-raw"
	queueTestCategoryOut = "ani-ready"
)

type queueTorrentClient struct {
	mu               sync.Mutex
	byHash           map[string]TorrentDownload
	categorySavePath map[string]string
}

func (c *queueTorrentClient) GetDownload(_ context.Context, hash string) (TorrentDownload, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	dl, ok := c.byHash[hash]
	if !ok {
		return TorrentDownload{}, domain.ErrAnimeProcDownloadNotFound
	}
	return dl, nil
}

func (c *queueTorrentClient) GetCategorySavePath(_ context.Context, category string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.categorySavePath[category]
	if !ok || strings.TrimSpace(p) == "" {
		return "", domain.ErrAnimeProcTargetCategoryNotSet
	}
	return p, nil
}

func (*queueTorrentClient) RenameFile(context.Context, string, string, string) error { return nil }
func (*queueTorrentClient) SetCategory(context.Context, string, string) error        { return nil }
func (*queueTorrentClient) EnsureTagAndAssign(context.Context, string, string) error { return nil }

type funcDiskSpaceChecker struct {
	fn func(ctx context.Context, targetDir string, reqBytes, reqInodes uint64) error
}

func (c *funcDiskSpaceChecker) CheckTargetSpace(ctx context.Context, targetDir string, reqBytes, reqInodes uint64) error {
	if c.fn == nil {
		return nil
	}
	return c.fn(ctx, targetDir, reqBytes, reqInodes)
}

type queueGuard struct {
	mu      sync.Mutex
	locked  map[string]bool
	history []string
}

func newQueueGuard() *queueGuard {
	return &queueGuard{locked: make(map[string]bool)}
}

func (g *queueGuard) Lock(_ context.Context, hash string) (func(), error) {
	g.mu.Lock()
	g.locked[hash] = true
	g.history = append(g.history, hash)
	g.mu.Unlock()
	return func() {
		g.mu.Lock()
		delete(g.locked, hash)
		g.mu.Unlock()
	}, nil
}

func (g *queueGuard) isLocked(hash string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.locked[hash]
}

func newQueueTestPlan(t *testing.T, rawDir, hash, title string) domain.AnimeEnrichmentPlan {
	t.Helper()
	srcRel := title + "/ep01.mkv"
	writeTestFile(t, filepath.Join(rawDir, filepath.FromSlash(srcRel)), 1024)
	return domain.AnimeEnrichmentPlan{
		TorrentHash:     hash,
		Title:           title,
		SeasonCode:      "S01",
		DefaultStrategy: domain.StrategyRemux,
		Episodes: []domain.AnimeEpisodePlan{
			{
				EpisodeNumber:   1,
				EpisodeCode:     "E01",
				VideoSourcePath: srcRel,
				RemuxTargetName: title + " - S01E01.mkv",
			},
		},
	}
}

func newQueueTestFixture(t *testing.T, bgCtx context.Context, runner RemuxRunner, disk DiskSpaceChecker, maxConcurrent int) (svc *Service, history *fakeHistoryStore, guard *queueGuard, plan1, plan2 domain.AnimeEnrichmentPlan) {
	t.Helper()
	base := t.TempDir()
	rawDir := filepath.Join(base, queueTestCategoryRaw)
	readyDir := filepath.Join(base, queueTestCategoryOut)
	plan1 = newQueueTestPlan(t, rawDir, queueTestHash1, queueTestShowA)
	plan2 = newQueueTestPlan(t, rawDir, queueTestHash2, queueTestShowB)
	qbit := &queueTorrentClient{
		byHash: map[string]TorrentDownload{
			queueTestHash1: {Hash: queueTestHash1, Category: queueTestCategoryRaw, SavePath: rawDir, State: "uploading"},
			queueTestHash2: {Hash: queueTestHash2, Category: queueTestCategoryRaw, SavePath: rawDir, State: "uploading"},
		},
		categorySavePath: map[string]string{queueTestCategoryOut: readyDir},
	}
	history = &fakeHistoryStore{}
	guard = newQueueGuard()
	svc = NewService(bgCtx, qbit, history, runner, &fakeArtifactChecker{}, disk, Options{
		EnrichedCategory:   queueTestCategoryOut,
		MaxConcurrentRemux: maxConcurrent,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.SetScopeCapturer(&staticPresentCapturer{})
	svc.SetMutationGuard(guard)
	return svc, history, guard, plan1, plan2
}

func updateMaxInt32(target *atomic.Int32, value int32) {
	for {
		prev := target.Load()
		if value <= prev || target.CompareAndSwap(prev, value) {
			return
		}
	}
}

func TestService_RemuxConcurrencyQueue(t *testing.T) {
	t.Parallel()

	t.Run("default concurrency serializes distinct hashes", func(t *testing.T) {
		t.Parallel()
		testRemuxQueueSerializesDefault(t)
	})
	t.Run("queued job rechecks disk space inside exclusive slot", func(t *testing.T) {
		t.Parallel()
		testRemuxQueueRechecksDiskInSlot(t)
	})
	t.Run("canceling bgCtx wakes queued job cleanly", func(t *testing.T) {
		t.Parallel()
		testRemuxQueueCancelWhileWaiting(t)
	})
	t.Run("explicit MaxConcurrentRemux allows parallel workers", func(t *testing.T) {
		t.Parallel()
		testRemuxQueueExplicitParallelism(t)
	})
}

func testRemuxQueueSerializesDefault(t *testing.T) {
	t.Helper()
	var inFlight, maxInFlight atomic.Int32
	job1Started := make(chan struct{})
	job2Started := make(chan struct{})
	releaseJob1 := make(chan struct{})

	runner := &fakeRemuxRunner{
		remuxFn: func(runCtx context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
			cur := inFlight.Add(1)
			updateMaxInt32(&maxInFlight, cur)
			defer inFlight.Add(-1)

			if strings.HasPrefix(in.TargetName, queueTestShowA) {
				close(job1Started)
				select {
				case <-releaseJob1:
				case <-runCtx.Done():
					return RemuxEpisodeOutput{}, runCtx.Err()
				}
			} else {
				close(job2Started)
			}
			finalPath := filepath.Join(in.TargetDir, in.TargetName)
			writeTestFile(t, finalPath, 1024)
			return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
		},
	}

	svc, history, guard, plan1, plan2 := newQueueTestFixture(t, t.Context(), runner, &fakeDiskSpaceChecker{}, 0)

	res1, err := svc.ProcessAnime(t.Context(), domain.AnimeProcessRequest{Plan: plan1, Strategy: domain.StrategyRemux})
	require.NoError(t, err)
	require.Equal(t, domain.AnimeProcessStateStarted, res1.State)
	<-job1Started

	res2, err := svc.ProcessAnime(t.Context(), domain.AnimeProcessRequest{Plan: plan2, Strategy: domain.StrategyRemux})
	require.NoError(t, err)
	require.Equal(t, domain.AnimeProcessStateStarted, res2.State)

	select {
	case <-job2Started:
		t.Fatal("second remux started while first job held the default slot")
	case <-time.After(50 * time.Millisecond):
	}

	close(releaseJob1)
	svc.Wait()

	require.Equal(t, int32(1), maxInFlight.Load())
	require.Len(t, history.stagedCalls, 2)
	require.False(t, guard.isLocked(queueTestHash1))
	require.False(t, guard.isLocked(queueTestHash2))
}

func testRemuxQueueRechecksDiskInSlot(t *testing.T) {
	t.Helper()
	var callsMu sync.Mutex
	callsByDir := make(map[string]int)
	var job1Started = make(chan struct{})
	var releaseJob1 = make(chan struct{})
	var job2Remuxed atomic.Bool

	disk := &funcDiskSpaceChecker{
		fn: func(_ context.Context, targetDir string, _, _ uint64) error {
			callsMu.Lock()
			callsByDir[targetDir]++
			count := callsByDir[targetDir]
			callsMu.Unlock()
			// Preflight (count == 1) succeeds for both jobs; ShowB fails its in-slot re-check (count == 2).
			if strings.Contains(targetDir, queueTestShowB) && count >= 2 {
				return domain.ErrAnimeProcInsufficientDiskSpace
			}
			return nil
		},
	}

	runner := &fakeRemuxRunner{
		remuxFn: func(runCtx context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
			if strings.HasPrefix(in.TargetName, queueTestShowA) {
				close(job1Started)
				select {
				case <-releaseJob1:
				case <-runCtx.Done():
					return RemuxEpisodeOutput{}, runCtx.Err()
				}
			} else {
				job2Remuxed.Store(true)
			}
			finalPath := filepath.Join(in.TargetDir, in.TargetName)
			writeTestFile(t, finalPath, 1024)
			return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
		},
	}

	svc, history, guard, plan1, plan2 := newQueueTestFixture(t, t.Context(), runner, disk, 0)

	_, err := svc.ProcessAnime(t.Context(), domain.AnimeProcessRequest{Plan: plan1, Strategy: domain.StrategyRemux})
	require.NoError(t, err)
	<-job1Started

	_, err = svc.ProcessAnime(t.Context(), domain.AnimeProcessRequest{Plan: plan2, Strategy: domain.StrategyRemux})
	require.NoError(t, err)

	close(releaseJob1)
	svc.Wait()

	require.False(t, job2Remuxed.Load(), "queued job must not run mkvmerge when in-slot disk check fails")
	require.Len(t, history.stagedCalls, 1)
	_, _, updates, _, _ := history.snapshot()
	require.Len(t, updates, 1)
	require.Equal(t, queueTestHash2, updates[0].hash)
	require.Equal(t, string(domain.StatusFailed), updates[0].status)
	require.Contains(t, updates[0].errText, domain.ErrAnimeProcInsufficientDiskSpace.Error())
	require.False(t, guard.isLocked(queueTestHash2))
}

func testRemuxQueueCancelWhileWaiting(t *testing.T) {
	t.Helper()
	bgCtx, bgCancel := context.WithCancel(t.Context())
	defer bgCancel()

	job1Started := make(chan struct{})
	var job2Remuxed atomic.Bool
	runner := &fakeRemuxRunner{
		remuxFn: func(runCtx context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
			if strings.HasPrefix(in.TargetName, queueTestShowA) {
				close(job1Started)
				<-runCtx.Done()
				return RemuxEpisodeOutput{}, runCtx.Err()
			}
			job2Remuxed.Store(true)
			return RemuxEpisodeOutput{}, runCtx.Err()
		},
	}

	svc, history, guard, plan1, plan2 := newQueueTestFixture(t, bgCtx, runner, &fakeDiskSpaceChecker{}, 0)

	_, err := svc.ProcessAnime(t.Context(), domain.AnimeProcessRequest{Plan: plan1, Strategy: domain.StrategyRemux})
	require.NoError(t, err)
	<-job1Started

	_, err = svc.ProcessAnime(t.Context(), domain.AnimeProcessRequest{Plan: plan2, Strategy: domain.StrategyRemux})
	require.NoError(t, err)

	time.Sleep(30 * time.Millisecond)
	bgCancel()
	svc.Wait()

	require.False(t, job2Remuxed.Load())
	require.False(t, svc.isActive(queueTestHash2))
	require.False(t, guard.isLocked(queueTestHash2))

	_, _, updates, _, _ := history.snapshot()
	var gotJob2 bool
	for _, u := range updates {
		if u.hash == queueTestHash2 {
			gotJob2 = true
			require.Equal(t, string(domain.StatusFailed), u.status)
			require.Contains(t, u.errText, "waiting in queue")
		}
	}
	require.True(t, gotJob2, "expected failed status update for queued job canceled before slot acquisition")
}

func testRemuxQueueExplicitParallelism(t *testing.T) {
	t.Helper()
	var inFlight, maxInFlight, entered atomic.Int32
	bothEntered := make(chan struct{})

	runner := &fakeRemuxRunner{
		remuxFn: func(runCtx context.Context, in RemuxEpisodeInput) (RemuxEpisodeOutput, error) {
			cur := inFlight.Add(1)
			updateMaxInt32(&maxInFlight, cur)
			defer inFlight.Add(-1)

			if entered.Add(1) == 2 {
				close(bothEntered)
			}
			select {
			case <-bothEntered:
			case <-runCtx.Done():
				return RemuxEpisodeOutput{}, runCtx.Err()
			}
			finalPath := filepath.Join(in.TargetDir, in.TargetName)
			writeTestFile(t, finalPath, 1024)
			return RemuxEpisodeOutput{FinalPath: finalPath, FileSize: 1024}, nil
		},
	}

	svc, history, _, plan1, plan2 := newQueueTestFixture(t, t.Context(), runner, &fakeDiskSpaceChecker{}, 2)

	_, err := svc.ProcessAnime(t.Context(), domain.AnimeProcessRequest{Plan: plan1, Strategy: domain.StrategyRemux})
	require.NoError(t, err)
	_, err = svc.ProcessAnime(t.Context(), domain.AnimeProcessRequest{Plan: plan2, Strategy: domain.StrategyRemux})
	require.NoError(t, err)

	svc.Wait()

	require.Equal(t, int32(2), maxInFlight.Load())
	require.Len(t, history.stagedCalls, 2)
}
