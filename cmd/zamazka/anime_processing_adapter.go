package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"zamazka/internal/domain"
	qbtypes "zamazka/internal/infra/qbittorrent/types"
	"zamazka/internal/infra/remuxer"
	"zamazka/internal/usecase/animeprocessing"
)

// qbAnimeProcessingAdapter адаптирует клиент qBittorrent к потребительскому интерфейсу обработки аниме.
type qbAnimeProcessingAdapter struct {
	client qbtypes.Client
}

// newQBAnimeProcessingAdapter создаёт адаптер qBittorrent для сервиса обработки сложных аниме.
func newQBAnimeProcessingAdapter(client qbtypes.Client) animeprocessing.TorrentClient {
	return &qbAnimeProcessingAdapter{client: client}
}

func (a *qbAnimeProcessingAdapter) GetDownload(ctx context.Context, hash string) (animeprocessing.TorrentDownload, error) {
	if a.client == nil {
		return animeprocessing.TorrentDownload{}, domain.ErrAnimeProcQBittorrentUnavailable
	}

	targetHash := strings.TrimSpace(hash)
	if targetHash == "" {
		return animeprocessing.TorrentDownload{}, domain.ErrAnimeProcDownloadNotFound
	}

	items, err := a.client.GetDownloadsByHashes(ctx, []string{targetHash})
	if err != nil {
		return animeprocessing.TorrentDownload{}, mapQBAnimeProcessingError(err)
	}

	for i := range items {
		d := &items[i]
		if d.Hash != targetHash {
			continue
		}
		return animeprocessing.TorrentDownload{
			Hash:        d.Hash,
			Name:        d.Name,
			Category:    d.Category,
			SavePath:    d.SavePath,
			ContentPath: d.ContentPath,
			State:       d.State,
			AutoTMM:     d.AutoTMM,
			Tags:        parseQBTags(d.Tags),
		}, nil
	}

	return animeprocessing.TorrentDownload{}, domain.ErrAnimeProcDownloadNotFound
}

func (a *qbAnimeProcessingAdapter) GetCategorySavePath(ctx context.Context, category string) (string, error) {
	if a.client == nil {
		return "", domain.ErrAnimeProcQBittorrentUnavailable
	}

	targetCategory := strings.TrimSpace(category)
	if targetCategory == "" {
		return "", fmt.Errorf("%w: category name is empty", domain.ErrAnimeProcTargetCategoryNotSet)
	}

	categories, err := a.client.GetCategories(ctx)
	if err != nil {
		return "", mapQBAnimeProcessingError(err)
	}

	cat, ok := categories[targetCategory]
	if !ok {
		return "", fmt.Errorf("%w: category %q not found", domain.ErrAnimeProcTargetCategoryNotSet, targetCategory)
	}

	savePath := strings.TrimSpace(cat.SavePath)
	if savePath == "" {
		return "", fmt.Errorf("%w: category %q save path is empty", domain.ErrAnimeProcTargetCategoryNotSet, targetCategory)
	}

	return savePath, nil
}

func (a *qbAnimeProcessingAdapter) RenameFile(ctx context.Context, hash, oldPath, newPath string) error {
	if a.client == nil {
		return domain.ErrAnimeProcQBittorrentUnavailable
	}

	if err := a.client.RenameFile(ctx, strings.TrimSpace(hash), oldPath, newPath); err != nil {
		return mapQBAnimeProcessingError(err)
	}
	return nil
}

func (a *qbAnimeProcessingAdapter) SetCategory(ctx context.Context, hash, category string) error {
	if a.client == nil {
		return domain.ErrAnimeProcQBittorrentUnavailable
	}

	if err := a.client.SetCategory(ctx, strings.TrimSpace(hash), strings.TrimSpace(category)); err != nil {
		return mapQBAnimeProcessingError(err)
	}
	return nil
}

func (a *qbAnimeProcessingAdapter) EnsureTagAndAssign(ctx context.Context, hash, tag string) error {
	if a.client == nil {
		return domain.ErrAnimeProcQBittorrentUnavailable
	}

	trimmedTag := strings.TrimSpace(tag)
	if trimmedTag == "" {
		return errors.New("remux tag is required")
	}

	tags := []string{trimmedTag}
	if err := a.client.CreateTags(ctx, tags); err != nil {
		return mapQBAnimeTagError(err)
	}
	if err := a.client.AddTags(ctx, strings.TrimSpace(hash), tags); err != nil {
		return mapQBAnimeTagError(err)
	}
	return nil
}

func mapQBAnimeTagError(err error) error {
	var connErr *qbtypes.ConnectionError
	if (errors.As(err, &connErr) && connErr.Kind == qbtypes.ConnectionTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w: %w", domain.ErrAnimeProcQBittorrentUnavailable, domain.ErrHistoryTorrentOutcomeUnknown, safeQBAnimeError{err: err})
	}
	return mapQBAnimeProcessingError(err)
}

func mapQBAnimeProcessingError(err error) error {
	var authErr *qbtypes.AuthError
	if errors.As(err, &authErr) {
		return fmt.Errorf("%w: %w", domain.ErrAnimeProcQBittorrentUnavailable, safeQBAnimeError{err: err})
	}

	var connErr *qbtypes.ConnectionError
	if errors.As(err, &connErr) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %w", domain.ErrAnimeProcQBittorrentUnavailable, safeQBAnimeError{err: err})
	}

	return safeQBAnimeError{err: err}
}

// safeQBAnimeError скрывает сырой текст ответа qBittorrent от сообщений ошибок,
// сохраняя исходную причину для errors.Is/errors.As.
type safeQBAnimeError struct {
	err error
}

func (e safeQBAnimeError) Error() string {
	if e.err == nil {
		return "qbittorrent client error"
	}
	var authErr *qbtypes.AuthError
	if errors.As(e.err, &authErr) {
		return "qbittorrent authentication failed"
	}
	var connErr *qbtypes.ConnectionError
	if errors.As(e.err, &connErr) {
		switch connErr.Kind {
		case qbtypes.ConnectionTimeout:
			return "qbittorrent connection timed out"
		case qbtypes.ConnectionTLS:
			return "qbittorrent TLS connection failed"
		default:
			return "qbittorrent network connection failed"
		}
	}
	if errors.Is(e.err, context.DeadlineExceeded) {
		return "qbittorrent request timed out"
	}
	if errors.Is(e.err, context.Canceled) {
		return "qbittorrent request canceled"
	}
	return "qbittorrent request failed"
}

func (e safeQBAnimeError) Unwrap() error {
	return e.err
}

// remuxRunnerAdapter адаптирует remuxer.MKVMergeRunner к интерфейсу animeprocessing.RemuxRunner.
type remuxRunnerAdapter struct {
	runner *remuxer.MKVMergeRunner
}

// newRemuxRunnerAdapter создаёт адаптер раннера mkvmerge для сервиса обработки аниме.
func newRemuxRunnerAdapter(runner *remuxer.MKVMergeRunner) animeprocessing.RemuxRunner {
	return &remuxRunnerAdapter{runner: runner}
}

func (a *remuxRunnerAdapter) CheckAvailable() error {
	if a.runner == nil {
		return errors.New("remux runner is not configured")
	}
	return a.runner.CheckAvailable()
}

//nolint:gocritic // hugeParam: удовлетворяет контракту animeprocessing.RemuxRunner
func (a *remuxRunnerAdapter) RemuxEpisode(ctx context.Context, in animeprocessing.RemuxEpisodeInput) (animeprocessing.RemuxEpisodeOutput, error) {
	if a.runner == nil {
		return animeprocessing.RemuxEpisodeOutput{}, errors.New("remux runner is not configured")
	}
	out, err := a.runner.RemuxPlanEpisode(ctx, &remuxer.PlanEpisodeInput{
		SourceDir:  in.SourceDir,
		TargetDir:  in.TargetDir,
		TargetName: in.TargetName,
		VideoPath:  in.VideoPath,
		Tracks:     in.Tracks,
		FontPaths:  in.FontPaths,
		TempSubDir: in.TempSubDir,
	})
	if err != nil {
		return animeprocessing.RemuxEpisodeOutput{}, err
	}
	return animeprocessing.RemuxEpisodeOutput{
		FinalPath: out.FinalPath,
		FileSize:  out.FileSize,
	}, nil
}

type stagedFSVerifier interface {
	Verify(ctx context.Context, scope *domain.HistoryScope) (domain.HistoryPathEvidenceSet, error)
}

var _ animeprocessing.RemuxStageChecker = (*remuxStageCheckerAdapter)(nil)

// remuxStageCheckerAdapter объединяет проверку пути/идентичности через historyfs
// и проверку MKV-заголовка/размера через remuxer.MKVChecker для подготовленной стадии переупаковки.
type remuxStageCheckerAdapter struct {
	fs  stagedFSVerifier
	mkv animeprocessing.RemuxArtifactChecker
}

// newRemuxStageCheckerAdapter собирает составной проверщик подготовленных артефактов переупаковки.
func newRemuxStageCheckerAdapter(fs stagedFSVerifier, mkv animeprocessing.RemuxArtifactChecker) animeprocessing.RemuxStageChecker {
	return &remuxStageCheckerAdapter{fs: fs, mkv: mkv}
}

func (a *remuxStageCheckerAdapter) CheckStagedArtifacts(
	ctx context.Context,
	completion *domain.RemuxCompletion,
) (animeprocessing.RemuxStageCheckOutcome, string, error) {
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	if completion == nil {
		return "", "", errors.New("remux completion is nil")
	}
	if a.fs == nil {
		return "", "", errors.New("history filesystem verifier is required")
	}

	scope, earlyOutcome, earlyReason := buildStagedVerificationScope(completion)
	if earlyOutcome != "" {
		return earlyOutcome, earlyReason, nil
	}

	evidence, err := a.fs.Verify(ctx, &scope)
	if err != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		return animeprocessing.RemuxStageCheckTransientError, fmt.Sprintf("open media root %q: %v", scope.Root, err), nil
	}
	if len(evidence.Items) != len(completion.Fact.Files) {
		return animeprocessing.RemuxStageCheckMissingOrCorrupted, "staged remux evidence count mismatch", nil
	}

	outcome, reason, transientReason := classifyStagedEvidence(evidence.Items)
	if outcome != "" {
		return outcome, reason, nil
	}

	mkvOutcome, mkvReason, mkvTransient, err := a.checkStagedMKVFiles(ctx, evidence.Items, completion.Fact.Files)
	if err != nil {
		return "", "", err
	}
	if mkvOutcome != "" {
		return mkvOutcome, mkvReason, nil
	}

	if transientReason == "" {
		transientReason = mkvTransient
	}
	if transientReason != "" {
		return animeprocessing.RemuxStageCheckTransientError, transientReason, nil
	}
	return animeprocessing.RemuxStageCheckOK, "", nil
}

func buildStagedVerificationScope(completion *domain.RemuxCompletion) (domain.HistoryScope, animeprocessing.RemuxStageCheckOutcome, string) {
	mediaRoot, sharedPaths := resolveStagedMediaScope(completion.Fact.Scopes)
	if mediaRoot == "" {
		return domain.HistoryScope{}, animeprocessing.RemuxStageCheckMissingOrCorrupted, "staged remux has no media root scope"
	}
	if len(completion.Fact.Files) == 0 {
		return domain.HistoryScope{}, animeprocessing.RemuxStageCheckMissingOrCorrupted, "staged remux has no artifacts"
	}

	scope := domain.HistoryScope{
		Root:        mediaRoot,
		MediaRoot:   mediaRoot,
		SharedPaths: sharedPaths,
		Paths:       make([]domain.HistoryPath, 0, len(completion.Fact.Files)),
	}
	for i := range completion.Fact.Files {
		f := &completion.Fact.Files[i]
		scope.Paths = append(scope.Paths, domain.HistoryPath{
			Path:     f.Path,
			Kind:     f.Kind,
			Identity: f.Identity,
		})
	}
	return scope, "", ""
}

func classifyStagedEvidence(items []domain.HistoryPathEvidence) (outcome animeprocessing.RemuxStageCheckOutcome, reason, transientReason string) {
	for i := range items {
		item := &items[i]
		switch item.State {
		case domain.HistoryPathPresent:
		case domain.HistoryPathAbsent:
			return animeprocessing.RemuxStageCheckMissingOrCorrupted, fmt.Sprintf("artifact missing: %s", item.Path), ""
		case domain.HistoryPathMismatch, domain.HistoryPathOutsideRoot, domain.HistoryPathShared:
			detail := item.Detail
			if detail == "" {
				detail = string(item.State)
			}
			return animeprocessing.RemuxStageCheckMissingOrCorrupted, fmt.Sprintf("artifact invalid (%s): %s", detail, item.Path), ""
		case domain.HistoryPathAccessDenied:
			if transientReason == "" {
				transientReason = fmt.Sprintf("access denied: %s", item.Path)
			}
		default:
			return animeprocessing.RemuxStageCheckMissingOrCorrupted, fmt.Sprintf("unexpected artifact state (%s): %s", item.State, item.Path), ""
		}
	}
	return "", "", transientReason
}

func (a *remuxStageCheckerAdapter) checkStagedMKVFiles(
	ctx context.Context,
	items []domain.HistoryPathEvidence,
	files []domain.HistoryFactFile,
) (outcome animeprocessing.RemuxStageCheckOutcome, reason, transientReason string, err error) {
	for i := range items {
		item := &items[i]
		if item.State != domain.HistoryPathPresent || item.Kind != domain.ArtifactRemuxEpisode {
			continue
		}
		if a.mkv == nil {
			return "", "", "", errors.New("mkv checker is required")
		}
		status, checkErr := a.mkv.CheckMKV(ctx, item.Path, files[i].Identity.Size)
		if checkErr != nil {
			if ctx.Err() != nil {
				return "", "", "", ctx.Err()
			}
			if transientReason == "" {
				transientReason = fmt.Sprintf("check mkv %s: %v", item.Path, checkErr)
			}
			continue
		}
		if status != domain.RemuxFileIntact {
			return animeprocessing.RemuxStageCheckMissingOrCorrupted, fmt.Sprintf("mkv %s: %s", status, item.Path), "", nil
		}
	}
	return "", "", transientReason, nil
}

func resolveStagedMediaScope(scopes []domain.HistoryScope) (mediaRoot string, sharedPaths []string) {
	for i := range scopes {
		if mr := strings.TrimSpace(scopes[i].MediaRoot); mr != "" {
			mediaRoot = filepath.Clean(mr)
			break
		}
	}
	if mediaRoot == "" {
		for i := range scopes {
			if r := strings.TrimSpace(scopes[i].Root); r != "" {
				mediaRoot = filepath.Clean(r)
				break
			}
		}
	}
	if mediaRoot == "" {
		return "", nil
	}
	seen := make(map[string]struct{})
	for i := range scopes {
		mr := strings.TrimSpace(scopes[i].MediaRoot)
		if mr != "" && filepath.Clean(mr) != mediaRoot {
			continue
		}
		if mr == "" && filepath.Clean(strings.TrimSpace(scopes[i].Root)) != mediaRoot {
			continue
		}
		for _, p := range scopes[i].SharedPaths {
			clean := filepath.Clean(p)
			if _, ok := seen[clean]; ok {
				continue
			}
			seen[clean] = struct{}{}
			sharedPaths = append(sharedPaths, p)
		}
	}
	return mediaRoot, sharedPaths
}
