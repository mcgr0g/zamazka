package domain

import (
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

type matchedCandidate struct {
	cand      RedownloadHistoryCandidate
	diff      RedownloadFileDiff
	pathMatch bool
}

// EvaluateRedownloadMatch сопоставляет полностью скачанную загрузку с завершёнными
// записями истории того же типа контента по каталогу содержимого / корневой папке
// и исходному составу/размерам файлов из InputSnapshot.
func EvaluateRedownloadMatch(
	dl *RedownloadTorrentInput,
	files []InputSnapshotFile,
	candidates []RedownloadHistoryCandidate,
) RedownloadMatchResult {
	if dl == nil || len(files) == 0 || len(candidates) == 0 {
		return RedownloadMatchResult{Status: RedownloadStatusNone}
	}

	newRoot := detectCommonRoot(files)
	newMap := buildInnerFileSizeMap(files, newRoot)
	if len(newMap) == 0 {
		return RedownloadMatchResult{Status: RedownloadStatusNone}
	}

	dlHash := strings.TrimSpace(dl.Hash)
	var (
		confirmed       []matchedCandidate
		weakPathMatches []matchedCandidate
	)

	for i := range candidates {
		cand := &candidates[i]
		if shouldSkipRedownloadCandidate(dlHash, cand) {
			continue
		}

		oldRoot := detectCommonRoot(cand.Snapshot.Files)
		oldMap := buildInnerFileSizeMap(cand.Snapshot.Files, oldRoot)
		if len(oldMap) == 0 {
			continue
		}

		exactPath := matchesCandidatePath(dl, cand, newRoot, oldRoot)
		diff, ok := computeRedownloadDiff(oldMap, newMap, exactPath)
		if ok {
			confirmed = append(confirmed, matchedCandidate{
				cand:      *cand,
				diff:      diff,
				pathMatch: exactPath,
			})
			continue
		}
		if exactPath {
			weakPathMatches = append(weakPathMatches, matchedCandidate{
				cand:      *cand,
				diff:      diff,
				pathMatch: true,
			})
		}
	}

	return pickRedownloadMatch(confirmed, weakPathMatches)
}

func shouldSkipRedownloadCandidate(dlHash string, cand *RedownloadHistoryCandidate) bool {
	if cand == nil || len(cand.Snapshot.Files) == 0 {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(cand.TorrentHash), dlHash)
}

func pickRedownloadMatch(confirmed, weakPathMatches []matchedCandidate) RedownloadMatchResult {
	if len(confirmed) == 1 {
		chosen := confirmed[0]
		return RedownloadMatchResult{
			Status:    RedownloadStatusReady,
			Candidate: &chosen.cand,
			Diff:      chosen.diff,
			PathMatch: chosen.pathMatch,
		}
	}

	if len(confirmed) > 1 {
		var exact []matchedCandidate
		for i := range confirmed {
			if confirmed[i].pathMatch {
				exact = append(exact, confirmed[i])
			}
		}
		if len(exact) == 1 {
			chosen := exact[0]
			return RedownloadMatchResult{
				Status:    RedownloadStatusReady,
				Candidate: &chosen.cand,
				Diff:      chosen.diff,
				PathMatch: true,
			}
		}
		return RedownloadMatchResult{
			Status:          RedownloadStatusBlocked,
			BlockReason:     BlockAmbiguousMatch,
			AmbiguousTitles: collectAmbiguousTitles(confirmed),
			Detail:          "Найдено несколько подходящих записей в истории.",
		}
	}

	if len(weakPathMatches) > 0 {
		chosen := weakPathMatches[0]
		return RedownloadMatchResult{
			Status:      RedownloadStatusBlocked,
			BlockReason: BlockInsufficientSimilarity,
			Candidate:   &chosen.cand,
			Diff:        chosen.diff,
			PathMatch:   true,
			Detail:      "Имя корневой папки совпадает с историей, но состав и размеры файлов различаются слишком сильно.",
		}
	}

	return RedownloadMatchResult{Status: RedownloadStatusNone}
}

func collectAmbiguousTitles(matches []matchedCandidate) []string {
	seen := make(map[string]struct{}, len(matches))
	titles := make([]string, 0, len(matches))
	for i := range matches {
		title := strings.TrimSpace(matches[i].cand.Title)
		if title == "" {
			title = strings.TrimSpace(matches[i].cand.TorrentHash)
		}
		if title == "" {
			continue
		}
		if _, ok := seen[title]; ok {
			continue
		}
		seen[title] = struct{}{}
		titles = append(titles, title)
	}
	sort.Strings(titles)
	return titles
}

func detectCommonRoot(files []InputSnapshotFile) string {
	var common string
	for i := range files {
		norm := NormalizeSnapshotPath(files[i].Path)
		if norm == "" {
			continue
		}
		slashIdx := strings.IndexByte(norm, '/')
		if slashIdx <= 0 {
			return ""
		}
		seg := norm[:slashIdx]
		if common == "" {
			common = seg
			continue
		}
		if seg != common {
			return ""
		}
	}
	return common
}

func stripRootPrefix(normPath, root string) string {
	if root != "" && strings.HasPrefix(normPath, root+"/") {
		return strings.TrimPrefix(normPath, root+"/")
	}
	return normPath
}

func buildInnerFileSizeMap(files []InputSnapshotFile, root string) map[string]int64 {
	result := make(map[string]int64, len(files))
	for i := range files {
		norm := NormalizeSnapshotPath(files[i].Path)
		if norm == "" {
			continue
		}
		inner := stripRootPrefix(norm, root)
		result[inner] = files[i].Size
	}
	return result
}

func matchesCandidatePath(
	dl *RedownloadTorrentInput,
	cand *RedownloadHistoryCandidate,
	newRoot, oldRoot string,
) bool {
	if newRoot != "" && oldRoot != "" {
		return strings.EqualFold(newRoot, oldRoot)
	}
	if newRoot == "" && oldRoot == "" {
		return singleFileContentPathMatch(dl, cand)
	}
	return false
}

func singleFileContentPathMatch(dl *RedownloadTorrentInput, cand *RedownloadHistoryCandidate) bool {
	contentPath := strings.TrimSpace(dl.ContentPath)
	if contentPath == "" || len(cand.Snapshot.Files) != 1 {
		return false
	}
	oldFile := NormalizeSnapshotPath(cand.Snapshot.Files[0].Path)
	if oldFile == "" || strings.ContainsRune(oldFile, '/') {
		return false
	}

	dlClean := filepath.Clean(contentPath)
	if src := strings.TrimSpace(cand.Fact.SourcePath); src != "" {
		if comparablePathsEqual(dlClean, filepath.Join(src, oldFile)) {
			return true
		}
	}
	if sp := strings.TrimSpace(cand.SavePath); sp != "" {
		if comparablePathsEqual(dlClean, filepath.Join(sp, oldFile)) {
			return true
		}
	}
	return false
}

func computeRedownloadDiff(oldMap, newMap map[string]int64, exactPath bool) (RedownloadFileDiff, bool) {
	var (
		matchedOld   int
		unchanged    int
		sizeChanged  int
		unmatchedOld []int64
		unmatchedNew []int64
	)

	for oldPath, oldSize := range oldMap {
		if newSize, ok := newMap[oldPath]; ok {
			matchedOld++
			if newSize == oldSize {
				unchanged++
			} else {
				sizeChanged++
			}
			continue
		}
		unmatchedOld = append(unmatchedOld, oldSize)
	}

	for newPath, newSize := range newMap {
		if _, ok := oldMap[newPath]; !ok {
			unmatchedNew = append(unmatchedNew, newSize)
		}
	}

	diff := RedownloadFileDiff{
		OldFileCount:     len(oldMap),
		NewFileCount:     len(newMap),
		AddedCount:       len(unmatchedNew),
		RemovedCount:     len(unmatchedOld),
		SizeChangedCount: sizeChanged,
		UnchangedCount:   unchanged,
	}

	return classifyRedownloadDiff(&diff, matchedOld, exactPath, unmatchedOld, unmatchedNew)
}

func classifyRedownloadDiff(
	diff *RedownloadFileDiff,
	matchedOld int,
	exactPath bool,
	unmatchedOld, unmatchedNew []int64,
) (RedownloadFileDiff, bool) {
	if len(unmatchedOld) == 0 && len(unmatchedNew) == 0 {
		if diff.SizeChangedCount > 0 {
			if !exactPath && diff.UnchangedCount == 0 {
				return *diff, false
			}
			diff.ChangeKinds = []RedownloadChangeKind{RedownloadChangeSizeChanged}
		} else {
			diff.ChangeKinds = []RedownloadChangeKind{RedownloadChangeIdentical}
		}
		return *diff, true
	}

	if len(unmatchedOld) > 0 && exactPositiveSizeMultisetMatch(unmatchedOld, unmatchedNew) {
		diff.RenamedCount = len(unmatchedOld)
		diff.AddedCount = 0
		diff.RemovedCount = 0
		diff.ChangeKinds = appendSizeChangedKind([]RedownloadChangeKind{RedownloadChangeFilesRenamed}, diff.SizeChangedCount)
		return *diff, true
	}

	if matchedOld >= minOverlapCount(diff.OldFileCount) && len(unmatchedNew) > 0 && len(unmatchedOld) < matchedOld {
		if !exactPath && diff.UnchangedCount == 0 {
			return *diff, false
		}
		diff.ChangeKinds = appendSizeChangedKind([]RedownloadChangeKind{RedownloadChangeFilesAdded}, diff.SizeChangedCount)
		return *diff, true
	}

	return *diff, false
}

func appendSizeChangedKind(kinds []RedownloadChangeKind, sizeChanged int) []RedownloadChangeKind {
	if sizeChanged > 0 {
		return append(kinds, RedownloadChangeSizeChanged)
	}
	return kinds
}

func minOverlapCount(oldCount int) int {
	if oldCount <= 1 {
		return 1
	}
	return max(2, (oldCount+1)/2)
}

func exactPositiveSizeMultisetMatch(oldSizes, newSizes []int64) bool {
	if len(oldSizes) == 0 || len(oldSizes) != len(newSizes) {
		return false
	}
	counts := make(map[int64]int, len(oldSizes))
	for _, sz := range oldSizes {
		if sz <= 0 {
			return false
		}
		counts[sz]++
	}
	for _, sz := range newSizes {
		if sz <= 0 {
			return false
		}
		rem, ok := counts[sz]
		if !ok || rem <= 0 {
			return false
		}
		counts[sz] = rem - 1
	}
	return true
}

func comparablePathsEqual(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}
