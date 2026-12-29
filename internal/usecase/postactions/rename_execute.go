package postactions

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"zamazka/internal/domain"
)

func (s *Service) executeRenamePlan(ctx context.Context, rec *domain.PostActionRecord, plan *computedRenamePlan) (*domain.PostActionRenameOutcome, error) {
	key := rec.Completed.Summary.Key
	hash := strings.TrimSpace(rec.Completed.Summary.TorrentHash)

	outcome := &domain.PostActionRenameOutcome{
		Key:              key,
		Title:            plan.title,
		Subtitle:         plan.subtitle,
		CurrentTargetDir: plan.currentTargetDir,
		NewTargetDir:     plan.newTargetDir,
		Operations:       append([]domain.PostActionPlannedRename(nil), plan.plannedRenames...),
		Warnings:         append([]string(nil), plan.warnings...),
	}
	if plan.singleFilePosterRename != nil {
		outcome.Operations = append(outcome.Operations, *plan.singleFilePosterRename)
	}

	var (
		executedSteps   []domain.PostActionStep
		movedRemuxByDst map[string]domain.FileIdentity
		newPosterID     domain.FileIdentity
		execErr         error
	)

	if plan.isRemux {
		executedSteps, movedRemuxByDst, execErr = s.executeRemuxFileMoves(ctx, plan, outcome)
	} else {
		executedSteps, newPosterID, execErr = s.executeTorrentRenames(ctx, rec, hash, plan, outcome)
	}
	if execErr != nil {
		s.logAction(ctx, key, actionRename, "execute_renames", execErr)
		return outcome, execErr
	}

	nfoRoot := filepath.Clean(rec.SavePath)
	if plan.isRemux {
		nfoRoot = plan.mediaRoot
	}
	nfoIdentity, nfoErr := s.recreateNFOAfterRename(ctx, key, nfoRoot, plan, outcome, &executedSteps)

	oldPrivateDirs := collectScopePrivateDirs(rec.Completed.Fact.Scopes, plan.mediaRoot)
	dbUpdate := buildRenameDBUpdate(rec, plan, movedRemuxByDst, newPosterID, nfoIdentity, nfoErr == nil)

	if dbErr := s.repo.UpdateCompletedPostActions(ctx, dbUpdate); dbErr != nil {
		outcome.ExternalSucceeded = true
		outcome.HistoryUpdated = false
		outcome.Completed = false
		outcome.ExecutedSteps = executedSteps
		outcome.FailedStepLabel = "update history"
		outcome.RemainingSteps = append(outcome.RemainingSteps, domain.PostActionStep{
			Kind:    domain.PostActionStepUpdateHistory,
			Outcome: domain.PostActionStepError,
			Label:   "update history",
			Message: dbErr.Error(),
		})
		wrapped := fmt.Errorf("%w: %w", domain.ErrPostActionHistorySaveFailed, dbErr)
		s.logAction(ctx, key, actionRename, "db_commit", wrapped)
		return outcome, wrapped
	}

	executedSteps = append(executedSteps, domain.PostActionStep{
		Kind:    domain.PostActionStepUpdateHistory,
		Outcome: domain.PostActionStepDone,
		Label:   "update history",
	})
	outcome.NewRevision = dbUpdate.NewRevision
	outcome.HistoryUpdated = true

	if plan.isRemux && plan.dirWillMove && len(oldPrivateDirs) > 0 {
		s.cleanupOldRemuxDirs(ctx, key, plan.mediaRoot, oldPrivateDirs, outcome, &executedSteps)
	}

	outcome.ExecutedSteps = executedSteps
	if nfoErr != nil {
		outcome.Completed = false
		wrapped := fmt.Errorf("%w: %w", domain.ErrPostActionPartialFailure, nfoErr)
		s.logAction(ctx, key, actionRename, "recreate_nfo", wrapped)
		return outcome, wrapped
	}

	outcome.Completed = true
	s.logAction(ctx, key, actionRename, "done", nil, "operations_count", len(outcome.Operations))
	return outcome, nil
}

func (s *Service) recreateNFOAfterRename(
	ctx context.Context,
	key domain.HistoryKey,
	nfoRoot string,
	plan *computedRenamePlan,
	outcome *domain.PostActionRenameOutcome,
	executedSteps *[]domain.PostActionStep,
) (domain.FileIdentity, error) {
	if !plan.willRecreateNFO {
		return domain.FileIdentity{}, nil
	}
	nfo := buildEpisodeNFO(plan.title, plan.seasonNum, plan.newNFOEpisodeNum)
	nfoIdentity, nfoErr := s.files.WriteEpisodeNFO(ctx, nfoRoot, plan.newNFOPath, nfo)
	if nfoErr != nil {
		step := domain.PostActionStep{
			Kind:       domain.PostActionStepRecreateNFO,
			Outcome:    domain.PostActionStepError,
			SourcePath: plan.oldNFOArtifact.FilePath,
			TargetPath: plan.newNFOPath,
			Label:      fmt.Sprintf("recreate nfo %s", filepath.Base(plan.newNFOPath)),
			Message:    nfoErr.Error(),
		}
		outcome.RemainingSteps = append(outcome.RemainingSteps, step)
		outcome.FailedStepLabel = step.Label
		outcome.Warnings = append(outcome.Warnings, "Файлы переименованы, но nfo-файл не пересоздан — повторите создание с карточки.")
		return domain.FileIdentity{}, nfoErr
	}

	*executedSteps = append(*executedSteps, domain.PostActionStep{
		Kind:       domain.PostActionStepRecreateNFO,
		Outcome:    domain.PostActionStepDone,
		SourcePath: plan.oldNFOArtifact.FilePath,
		TargetPath: plan.newNFOPath,
		Label:      fmt.Sprintf("recreate nfo %s", filepath.Base(plan.newNFOPath)),
	})
	if !pathsEqual(plan.oldNFOArtifact.FilePath, plan.newNFOPath) {
		alreadyAbsent, rmErr := s.files.RemoveFile(ctx, nfoRoot, plan.oldNFOArtifact.FilePath)
		if rmErr != nil {
			outcome.Warnings = append(outcome.Warnings, fmt.Sprintf("Не удалось удалить прежний nfo-файл %s.", filepath.Base(plan.oldNFOArtifact.FilePath)))
			s.logAction(ctx, key, actionRename, "remove_old_nfo", rmErr)
		} else {
			stOutcome := domain.PostActionStepDone
			if alreadyAbsent {
				stOutcome = domain.PostActionStepAlreadyAbsent
			}
			*executedSteps = append(*executedSteps, domain.PostActionStep{
				Kind:       domain.PostActionStepRemoveOldNFO,
				Outcome:    stOutcome,
				SourcePath: plan.oldNFOArtifact.FilePath,
				Label:      fmt.Sprintf("remove old nfo %s", filepath.Base(plan.oldNFOArtifact.FilePath)),
			})
		}
	}
	return nfoIdentity, nil
}

func (s *Service) cleanupOldRemuxDirs(
	ctx context.Context,
	key domain.HistoryKey,
	mediaRoot string,
	oldPrivateDirs []string,
	outcome *domain.PostActionRenameOutcome,
	executedSteps *[]domain.PostActionStep,
) {
	cleanupResults := s.files.RemoveEmptyDirs(ctx, mediaRoot, oldPrivateDirs)
	for i := range cleanupResults {
		cr := cleanupResults[i]
		if cr.Err != nil {
			outcome.Warnings = append(outcome.Warnings, fmt.Sprintf("Не удалось удалить пустой каталог %s.", filepath.Base(cr.Dir)))
			s.logAction(ctx, key, actionRename, "cleanup_dir", cr.Err, "dir", cr.Dir)
			continue
		}
		stOutcome := domain.PostActionStepDone
		if cr.AlreadyAbsent {
			stOutcome = domain.PostActionStepAlreadyAbsent
		} else if cr.NotEmpty {
			stOutcome = domain.PostActionStepNotPerformed
		}
		*executedSteps = append(*executedSteps, domain.PostActionStep{
			Kind:       domain.PostActionStepCleanupDir,
			Outcome:    stOutcome,
			SourcePath: cr.Dir,
			Label:      fmt.Sprintf("cleanup dir %s", filepath.Base(cr.Dir)),
		})
	}
}

type orderedRenameStep struct {
	from  string
	to    string
	label string
}

func (s *Service) executeTorrentRenames(
	ctx context.Context,
	rec *domain.PostActionRecord,
	hash string,
	plan *computedRenamePlan,
	outcome *domain.PostActionRenameOutcome,
) (executed []domain.PostActionStep, posterID domain.FileIdentity, err error) {
	mutating := make([]orderedRenameStep, 0, len(plan.plannedRenames))
	for i := range plan.plannedRenames {
		p := &plan.plannedRenames[i]
		if domain.NormalizeSnapshotPath(p.CurrentPath) == domain.NormalizeSnapshotPath(p.TargetPath) {
			continue
		}
		mutating = append(mutating, orderedRenameStep{
			from:  p.CurrentPath,
			to:    p.TargetPath,
			label: fmt.Sprintf("rename %s -> %s", p.CurrentPath, p.TargetPath),
		})
	}

	seq := resolveTorrentRenameSequence(mutating)
	for i := range seq {
		st := seq[i]
		if renameErr := s.torrents.RenameFile(ctx, hash, st.from, st.to); renameErr != nil {
			stepOutcome := domain.PostActionStepError
			if errors.Is(renameErr, domain.ErrPostActionQBOutcomeUnknown) {
				stepOutcome = domain.PostActionStepUnknown
			}
			remaining := make([]domain.PostActionStep, 0, len(seq)-i+1)
			remaining = append(remaining, domain.PostActionStep{
				Kind:       domain.PostActionStepRenameFile,
				Outcome:    stepOutcome,
				SourcePath: st.from,
				TargetPath: st.to,
				Label:      st.label,
				Message:    renameErr.Error(),
			})
			for j := i + 1; j < len(seq); j++ {
				remaining = append(remaining, domain.PostActionStep{
					Kind:       domain.PostActionStepRenameFile,
					Outcome:    domain.PostActionStepNotPerformed,
					SourcePath: seq[j].from,
					TargetPath: seq[j].to,
					Label:      seq[j].label,
				})
			}
			if plan.singleFilePosterRename != nil {
				remaining = append(remaining, domain.PostActionStep{
					Kind:       domain.PostActionStepRenamePoster,
					Outcome:    domain.PostActionStepNotPerformed,
					SourcePath: plan.singleFilePosterRename.CurrentPath,
					TargetPath: plan.singleFilePosterRename.TargetPath,
					Label:      fmt.Sprintf("rename poster %s", filepath.Base(plan.singleFilePosterRename.TargetPath)),
				})
			}
			outcome.ExecutedSteps = executed
			outcome.RemainingSteps = remaining
			outcome.FailedStepLabel = st.label
			return executed, domain.FileIdentity{}, fmt.Errorf("%w: %w", domain.ErrPostActionPartialFailure, renameErr)
		}
		executed = append(executed, domain.PostActionStep{
			Kind:       domain.PostActionStepRenameFile,
			Outcome:    domain.PostActionStepDone,
			SourcePath: st.from,
			TargetPath: st.to,
			Label:      st.label,
		})
	}

	if plan.singleFilePosterRename != nil {
		pr := plan.singleFilePosterRename
		moved, mvErr := s.files.RenameFiles(ctx, filepath.Clean(rec.SavePath), []domain.PostActionFileMove{
			{
				SourcePath: pr.CurrentPath,
				TargetPath: pr.TargetPath,
				Kind:       string(domain.ArtifactPosterFile),
			},
		})
		if mvErr != nil {
			step := domain.PostActionStep{
				Kind:       domain.PostActionStepRenamePoster,
				Outcome:    domain.PostActionStepError,
				SourcePath: pr.CurrentPath,
				TargetPath: pr.TargetPath,
				Label:      fmt.Sprintf("rename poster %s -> %s", filepath.Base(pr.CurrentPath), filepath.Base(pr.TargetPath)),
				Message:    mvErr.Error(),
			}
			outcome.ExecutedSteps = executed
			outcome.RemainingSteps = []domain.PostActionStep{step}
			outcome.FailedStepLabel = step.Label
			return executed, domain.FileIdentity{}, fmt.Errorf("%w: %w", domain.ErrPostActionPartialFailure, mvErr)
		}
		if len(moved) > 0 {
			posterID = moved[0].Identity
		}
		executed = append(executed, domain.PostActionStep{
			Kind:       domain.PostActionStepRenamePoster,
			Outcome:    domain.PostActionStepDone,
			SourcePath: pr.CurrentPath,
			TargetPath: pr.TargetPath,
			Label:      fmt.Sprintf("rename poster %s -> %s", filepath.Base(pr.CurrentPath), filepath.Base(pr.TargetPath)),
		})
	}

	return executed, posterID, nil
}

func (s *Service) executeRemuxFileMoves(
	ctx context.Context,
	plan *computedRenamePlan,
	outcome *domain.PostActionRenameOutcome,
) (executed []domain.PostActionStep, movedByDst map[string]domain.FileIdentity, err error) {
	moves := make([]domain.PostActionFileMove, 0, len(plan.plannedRenames))
	for i := range plan.plannedRenames {
		p := &plan.plannedRenames[i]
		if pathsEqual(p.CurrentPath, p.TargetPath) {
			continue
		}
		moves = append(moves, domain.PostActionFileMove{
			SourcePath: p.CurrentPath,
			TargetPath: p.TargetPath,
			Kind:       p.Kind,
		})
	}
	if len(moves) == 0 {
		return nil, map[string]domain.FileIdentity{}, nil
	}

	results, mvErr := s.files.RenameFiles(ctx, plan.mediaRoot, moves)
	movedByDst = make(map[string]domain.FileIdentity, len(results))
	movedSrcSet := make(map[string]struct{}, len(results))
	for i := range results {
		r := results[i]
		movedByDst[normalizePathKey(r.TargetPath)] = r.Identity
		movedSrcSet[normalizePathKey(r.SourcePath)] = struct{}{}
		executed = append(executed, domain.PostActionStep{
			Kind:       domain.PostActionStepMoveArtifact,
			Outcome:    domain.PostActionStepDone,
			SourcePath: r.SourcePath,
			TargetPath: r.TargetPath,
			Label:      fmt.Sprintf("move %s -> %s", filepath.Base(r.SourcePath), filepath.Base(r.TargetPath)),
		})
	}

	if mvErr != nil {
		var remaining []domain.PostActionStep
		firstFailed := ""
		for i := range moves {
			m := moves[i]
			if _, ok := movedSrcSet[normalizePathKey(m.SourcePath)]; ok {
				continue
			}
			stOutcome := domain.PostActionStepNotPerformed
			msg := ""
			if firstFailed == "" {
				stOutcome = domain.PostActionStepError
				msg = mvErr.Error()
				firstFailed = fmt.Sprintf("move %s -> %s", filepath.Base(m.SourcePath), filepath.Base(m.TargetPath))
			}
			remaining = append(remaining, domain.PostActionStep{
				Kind:       domain.PostActionStepMoveArtifact,
				Outcome:    stOutcome,
				SourcePath: m.SourcePath,
				TargetPath: m.TargetPath,
				Label:      fmt.Sprintf("move %s -> %s", filepath.Base(m.SourcePath), filepath.Base(m.TargetPath)),
				Message:    msg,
			})
		}
		outcome.ExecutedSteps = executed
		outcome.RemainingSteps = remaining
		outcome.FailedStepLabel = firstFailed
		return executed, movedByDst, fmt.Errorf("%w: %w", domain.ErrPostActionPartialFailure, mvErr)
	}

	return executed, movedByDst, nil
}

// resolveTorrentRenameSequence упорядочивает переименования в qBittorrent:
// цепочки A->B, B->C идут с конца (B->C, A->B), а циклы A<->B разрываются
// через уникальное временное имя в том же каталоге.
func resolveTorrentRenameSequence(steps []orderedRenameStep) []orderedRenameStep {
	if len(steps) <= 1 {
		return steps
	}

	n := len(steps)
	srcIndex := make(map[string]int, n)
	reserved := make(map[string]struct{}, n*2)
	for i := range steps {
		normSrc := domain.NormalizeSnapshotPath(steps[i].from)
		normDst := domain.NormalizeSnapshotPath(steps[i].to)
		srcIndex[normSrc] = i
		reserved[strings.ToLower(normSrc)] = struct{}{}
		reserved[strings.ToLower(normDst)] = struct{}{}
	}

	// nextIdx[i] — индекс шага, освобождающего целевой путь steps[i].to, либо -1.
	nextIdx := make([]int, n)
	hasIncoming := make([]bool, n)
	for i := range steps {
		if j, ok := srcIndex[domain.NormalizeSnapshotPath(steps[i].to)]; ok && j != i {
			nextIdx[i] = j
			hasIncoming[j] = true
		} else {
			nextIdx[i] = -1
		}
	}

	emitted := make([]bool, n)
	out := emitRenameChains(steps, nextIdx, hasIncoming, emitted)
	return append(out, emitRenameCycles(steps, nextIdx, emitted, reserved)...)
}

func emitRenameChains(steps []orderedRenameStep, nextIdx []int, hasIncoming, emitted []bool) []orderedRenameStep {
	var out []orderedRenameStep
	for i := range steps {
		if hasIncoming[i] || emitted[i] {
			continue
		}
		var chain []int
		for cur := i; cur != -1 && !emitted[cur]; cur = nextIdx[cur] {
			chain = append(chain, cur)
			emitted[cur] = true
		}
		for k := len(chain) - 1; k >= 0; k-- {
			out = append(out, steps[chain[k]])
		}
	}
	return out
}

func emitRenameCycles(steps []orderedRenameStep, nextIdx []int, emitted []bool, reserved map[string]struct{}) []orderedRenameStep {
	var out []orderedRenameStep
	tmpSeq := 0
	for i := range steps {
		if emitted[i] {
			continue
		}
		var cycle []int
		for cur := i; cur != -1 && !emitted[cur]; cur = nextIdx[cur] {
			cycle = append(cycle, cur)
			emitted[cur] = true
		}
		if len(cycle) == 0 {
			continue
		}
		first := steps[cycle[0]]
		tmpSeq++
		tmpPath := uniqueTempRelPath(first.from, tmpSeq, reserved)
		out = append(out, orderedRenameStep{
			from:  first.from,
			to:    tmpPath,
			label: fmt.Sprintf("rename temp %s -> %s", first.from, tmpPath),
		})
		for k := len(cycle) - 1; k >= 1; k-- {
			out = append(out, steps[cycle[k]])
		}
		out = append(out, orderedRenameStep{
			from:  tmpPath,
			to:    first.to,
			label: fmt.Sprintf("rename temp %s -> %s", tmpPath, first.to),
		})
	}
	return out
}

func uniqueTempRelPath(refPath string, seq int, reserved map[string]struct{}) string {
	dir := dirOfRelPath(refPath)
	ext := path.Ext(normalizeSlashPath(refPath))
	tag := domain.NewUUIDv7()
	if len(tag) > tempTagLen {
		tag = tag[len(tag)-tempTagLen:]
	}
	for n := seq; ; n++ {
		name := fmt.Sprintf(".zamazka-tmp-%s-%d%s", tag, n, ext)
		cand := joinRelPath(dir, name)
		key := strings.ToLower(domain.NormalizeSnapshotPath(cand))
		if _, used := reserved[key]; !used {
			reserved[key] = struct{}{}
			return cand
		}
	}
}
