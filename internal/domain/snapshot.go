package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
)

// InputSnapshotVersion задаёт текущую версию контракта снимка входных файлов раздачи.
const InputSnapshotVersion = 1

// InputSnapshotFile описывает отдельный файл раздачи в версионированном снимке входа.
type InputSnapshotFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Kind string `json:"kind,omitempty"`
}

// InputSnapshot фиксирует состав файлов раздачи, версию правил и отпечаток на момент анализа.
type InputSnapshot struct {
	Version          int                 `json:"version"`
	TorrentHash      string              `json:"torrent_hash"`
	Files            []InputSnapshotFile `json:"files"`
	ParserVersion    string              `json:"parser_version"`
	ConfigVersion    string              `json:"config_version"`
	FilesFingerprint string              `json:"files_fingerprint"`
}

// NormalizeSnapshotPath приводит относительный путь файла раздачи к каноническому виду с прямыми слэшами.
func NormalizeSnapshotPath(raw string) string {
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	cleaned = strings.TrimLeft(cleaned, "/")
	if cleaned == "" {
		return ""
	}
	cleaned = path.Clean(cleaned)
	cleaned = strings.TrimLeft(cleaned, "/")
	if cleaned == "." {
		return ""
	}
	return cleaned
}

// BuildInputSnapshot строит канонически отсортированный снимок входных файлов раздачи с вычисленным отпечатком.
func BuildInputSnapshot(torrentHash string, files []InputSnapshotFile, parserVersion, configVersion string) InputSnapshot {
	hash := strings.TrimSpace(torrentHash)
	normalized := make([]InputSnapshotFile, 0, len(files))
	for i := range files {
		normalized = append(normalized, InputSnapshotFile{
			Path: NormalizeSnapshotPath(files[i].Path),
			Size: files[i].Size,
			Kind: strings.TrimSpace(files[i].Kind),
		})
	}

	sort.Slice(normalized, func(i, j int) bool {
		if normalized[i].Path != normalized[j].Path {
			return normalized[i].Path < normalized[j].Path
		}
		if normalized[i].Size != normalized[j].Size {
			return normalized[i].Size < normalized[j].Size
		}
		return normalized[i].Kind < normalized[j].Kind
	})

	return InputSnapshot{
		Version:          InputSnapshotVersion,
		TorrentHash:      hash,
		Files:            normalized,
		ParserVersion:    strings.TrimSpace(parserVersion),
		ConfigVersion:    strings.TrimSpace(configVersion),
		FilesFingerprint: ComputeFilesFingerprint(InputSnapshotVersion, hash, normalized),
	}
}

// ComputeFilesFingerprint вычисляет детерминированный SHA-256 отпечаток по версии, хешу раздачи
// и отсортированным парам (нормализованный путь, размер) без учёта классификации mediaparse.
func ComputeFilesFingerprint(version int, torrentHash string, files []InputSnapshotFile) string {
	type fpEntry struct {
		path string
		size int64
	}

	entries := make([]fpEntry, 0, len(files))
	for i := range files {
		entries = append(entries, fpEntry{
			path: NormalizeSnapshotPath(files[i].Path),
			size: files[i].Size,
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].path != entries[j].path {
			return entries[i].path < entries[j].path
		}
		return entries[i].size < entries[j].size
	})

	h := sha256.New()
	writeSnapshotUint64(h, uint64(int64(version))) //nolint:gosec // G115: сериализуется точное 64-битное представление версии снимка
	writeSnapshotLengthPrefixed(h, strings.TrimSpace(torrentHash))
	writeSnapshotLengthCount(h, len(entries))
	for i := range entries {
		writeSnapshotLengthPrefixed(h, entries[i].path)
		writeSnapshotUint64(h, uint64(entries[i].size)) //nolint:gosec // G115: сериализуется точное 64-битное представление размера файла
	}

	return hex.EncodeToString(h.Sum(nil))
}

// ValidateInputSnapshot проверяет целостность и внутреннюю согласованность снимка входа.
func ValidateInputSnapshot(snap *InputSnapshot, expectedHash string) error {
	if snap == nil {
		return fmt.Errorf("%w: input snapshot is nil", ErrApplyInvalidSnapshot)
	}
	if snap.Version != InputSnapshotVersion {
		return fmt.Errorf("%w: unsupported snapshot version %d", ErrApplyInvalidSnapshot, snap.Version)
	}

	snapHash := strings.TrimSpace(snap.TorrentHash)
	if snapHash == "" {
		return fmt.Errorf("%w: snapshot torrent hash is required", ErrApplyInvalidSnapshot)
	}

	expected := strings.TrimSpace(expectedHash)
	if expected != "" && snapHash != expected {
		return fmt.Errorf("%w: snapshot torrent hash %q does not match %q", ErrApplyInvalidSnapshot, snapHash, expected)
	}

	if len(snap.Files) == 0 {
		return fmt.Errorf("%w: snapshot contains no files", ErrApplyInvalidSnapshot)
	}

	for i := range snap.Files {
		norm := NormalizeSnapshotPath(snap.Files[i].Path)
		if norm == "" || norm == ".." || strings.HasPrefix(norm, "../") {
			return fmt.Errorf("%w: invalid snapshot file path %q", ErrApplyInvalidSnapshot, snap.Files[i].Path)
		}
		if snap.Files[i].Size < 0 {
			return fmt.Errorf("%w: negative file size for %q", ErrApplyInvalidSnapshot, snap.Files[i].Path)
		}
	}

	if strings.TrimSpace(snap.FilesFingerprint) == "" {
		return fmt.Errorf("%w: snapshot files fingerprint is required", ErrApplyInvalidSnapshot)
	}

	actualFP := ComputeFilesFingerprint(snap.Version, snapHash, snap.Files)
	if snap.FilesFingerprint != actualFP {
		return fmt.Errorf("%w: snapshot files fingerprint mismatch", ErrApplyInvalidSnapshot)
	}

	return nil
}

// ComputePlanDigest вычисляет SHA-256 контрольную сумму сериализованного JSON-плана.
func ComputePlanDigest(planJSON []byte) string {
	if len(bytes.TrimSpace(planJSON)) == 0 {
		return ""
	}
	sum := sha256.Sum256(planJSON)
	return hex.EncodeToString(sum[:])
}

func writeSnapshotLengthPrefixed(w io.Writer, s string) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(s))) //nolint:gosec // G115: длина пути/хеша в снимке не превышает uint32
	_, _ = w.Write(lenBuf[:])
	_, _ = io.WriteString(w, s)
}

func writeSnapshotLengthCount(w io.Writer, n int) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(n)) //nolint:gosec // G115: количество файлов в раздаче не превышает uint32
	_, _ = w.Write(lenBuf[:])
}

func writeSnapshotUint64(w io.Writer, v uint64) {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], v)
	_, _ = w.Write(buf[:])
}
