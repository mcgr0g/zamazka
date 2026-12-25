package domain

import (
	"fmt"
	"strings"
	"unicode"
)

const parentDirSegment = ".."

// RenamePair описывает одну пару относительных путей для валидации плана переименования.
type RenamePair struct {
	SourcePath string
	TargetPath string
}

// ValidateRelativeRenamePath проверяет, что относительный путь переименования не пуст,
// не является абсолютным, не содержит управляющих символов и сегментов ".", ".." или пустых сегментов.
func ValidateRelativeRenamePath(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%w: rename path is empty", ErrApplyInvalidPlan)
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) {
		return fmt.Errorf("%w: rename path %q must be relative", ErrApplyInvalidPlan, raw)
	}
	if hasWindowsDrivePrefix(trimmed) {
		return fmt.Errorf("%w: rename path %q must not contain drive prefix", ErrApplyInvalidPlan, raw)
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return fmt.Errorf("%w: rename path %q contains control characters", ErrApplyInvalidPlan, raw)
		}
	}

	slash := strings.ReplaceAll(trimmed, `\`, "/")
	segments := strings.Split(slash, "/")
	for _, seg := range segments {
		if seg == "" {
			return fmt.Errorf("%w: rename path %q contains empty segment", ErrApplyInvalidPlan, raw)
		}
		if seg == "." || seg == parentDirSegment {
			return fmt.Errorf("%w: rename path %q contains invalid segment %q", ErrApplyInvalidPlan, raw, seg)
		}
	}
	return nil
}

type normalizedRenamePair struct {
	srcRaw  string
	dstRaw  string
	normSrc string
	normDst string
}

// ValidateRenamePairs проверяет внутреннюю корректность списка переименований (включая DryRun):
//   - каждый SourcePath не пуст и не содержит обхода каталога;
//   - каждый TargetPath является корректным относительным путём;
//   - отсутствуют дубликаты SourcePath и TargetPath;
//   - отсутствуют пересекающиеся цепочки и циклы переименований (A -> B, B -> C или A -> B, B -> A).
func ValidateRenamePairs(pairs []RenamePair) error {
	normPairs, movingSources, err := normalizeAndCheckRenamePairs(pairs)
	if err != nil {
		return err
	}
	return checkRenameTargetCollisions(normPairs, nil, movingSources)
}

// ValidateRenamePairsAgainstSnapshot выполняет полную проверку списка переименований относительно снимка файлов:
//   - все проверки ValidateRenamePairs;
//   - snapshotFiles не должен быть пустым;
//   - каждый SourcePath присутствует в snapshotFiles;
//   - ни один мутирующий TargetPath не конфликтует с непереименовываемым файлом снимка.
func ValidateRenamePairsAgainstSnapshot(pairs []RenamePair, snapshotFiles []InputSnapshotFile) error {
	if len(snapshotFiles) == 0 {
		return fmt.Errorf("%w: snapshot files are required to validate rename plan", ErrApplyInvalidPlan)
	}
	normPairs, movingSources, err := normalizeAndCheckRenamePairs(pairs)
	if err != nil {
		return err
	}

	snapshotSet := buildSnapshotPathSet(snapshotFiles)
	for i := range normPairs {
		if _, ok := snapshotSet[normPairs[i].normSrc]; !ok {
			return fmt.Errorf("%w: source path %q is not in snapshot", ErrApplyInvalidPlan, normPairs[i].srcRaw)
		}
	}

	return checkRenameTargetCollisions(normPairs, snapshotSet, movingSources)
}

func normalizeAndCheckRenamePairs(pairs []RenamePair) (normPairs []normalizedRenamePair, movingSources map[string]struct{}, err error) {
	normPairs = make([]normalizedRenamePair, 0, len(pairs))
	seenSources := make(map[string]struct{}, len(pairs))
	seenTargets := make(map[string]struct{}, len(pairs))
	movingSources = make(map[string]struct{}, len(pairs))

	for i := range pairs {
		p := pairs[i]
		if strings.TrimSpace(p.SourcePath) == "" {
			return nil, nil, fmt.Errorf("%w: source path is empty", ErrApplyInvalidPlan)
		}
		if err := ValidateRelativeRenamePath(p.TargetPath); err != nil {
			return nil, nil, err
		}

		normSrc := NormalizeSnapshotPath(p.SourcePath)
		normDst := NormalizeSnapshotPath(p.TargetPath)
		if normSrc == "" || normSrc == parentDirSegment || strings.HasPrefix(normSrc, "../") {
			return nil, nil, fmt.Errorf("%w: invalid source path %q", ErrApplyInvalidPlan, p.SourcePath)
		}

		if _, dup := seenSources[normSrc]; dup {
			return nil, nil, fmt.Errorf("%w: duplicate source path %q", ErrApplyInvalidPlan, p.SourcePath)
		}
		seenSources[normSrc] = struct{}{}

		if _, dup := seenTargets[normDst]; dup {
			return nil, nil, fmt.Errorf("%w: duplicate target path %q", ErrApplyInvalidPlan, p.TargetPath)
		}
		seenTargets[normDst] = struct{}{}

		if normSrc != normDst {
			movingSources[normSrc] = struct{}{}
		}
		normPairs = append(normPairs, normalizedRenamePair{
			srcRaw:  p.SourcePath,
			dstRaw:  p.TargetPath,
			normSrc: normSrc,
			normDst: normDst,
		})
	}

	return normPairs, movingSources, nil
}

func buildSnapshotPathSet(snapshotFiles []InputSnapshotFile) map[string]struct{} {
	snapshotSet := make(map[string]struct{}, len(snapshotFiles))
	for i := range snapshotFiles {
		norm := NormalizeSnapshotPath(snapshotFiles[i].Path)
		if norm != "" {
			snapshotSet[norm] = struct{}{}
		}
	}
	return snapshotSet
}

func checkRenameTargetCollisions(
	normPairs []normalizedRenamePair,
	snapshotSet map[string]struct{},
	movingSources map[string]struct{},
) error {
	for i := range normPairs {
		np := normPairs[i]
		if np.normSrc == np.normDst {
			continue
		}
		if _, isMoving := movingSources[np.normDst]; isMoving {
			return fmt.Errorf("%w: overlapping rename target %q", ErrApplyInvalidPlan, np.dstRaw)
		}
		if snapshotSet != nil {
			if _, exists := snapshotSet[np.normDst]; exists {
				return fmt.Errorf("%w: target path %q collides with existing file", ErrApplyInvalidPlan, np.dstRaw)
			}
		}
	}
	return nil
}

func hasWindowsDrivePrefix(p string) bool {
	if len(p) < 2 || p[1] != ':' {
		return false
	}
	c := p[0]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
