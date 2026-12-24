package remuxer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"zamazka/internal/domain"
)

const ebmlHeaderLen = 4

var ebmlSignature = [ebmlHeaderLen]byte{0x1A, 0x45, 0xDF, 0xA3}

// MKVChecker выполняет быструю read-only проверку наличия и целостности готового MKV-файла на диске.
// Пассивно удовлетворяет интерфейсу animeanalysis.RemuxArtifactChecker.
type MKVChecker struct{}

// NewMKVChecker создаёт экземпляр read-only проверщика готовых MKV-файлов.
func NewMKVChecker() *MKVChecker {
	return &MKVChecker{}
}

// CheckDir проверяет, что каталог существует, является директорией и доступен для чтения.
func (*MKVChecker) CheckDir(ctx context.Context, dirPath string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("check dir context: %w", err)
	}
	trimmed := strings.TrimSpace(dirPath)
	if trimmed == "" {
		return errors.New("directory path is empty")
	}

	info, err := os.Stat(trimmed)
	if err != nil {
		return fmt.Errorf("stat directory %q: %w", trimmed, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("path %q is not a directory", trimmed)
	}

	//nolint:gosec // G304: read-only проверка доступности целевого каталога для чтения
	f, err := os.Open(trimmed)
	if err != nil {
		return fmt.Errorf("open directory %q: %w", trimmed, err)
	}
	_ = f.Close()
	return nil
}

// CheckMKV проверяет существование обычного файла, его ненулевой и ожидаемый размер и EBML-заголовок Matroska.
func (*MKVChecker) CheckMKV(ctx context.Context, path string, expectedSize int64) (domain.RemuxFileStatus, error) {
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("check mkv context: %w", err)
	}
	if strings.TrimSpace(path) == "" {
		return domain.RemuxFileMissing, nil
	}

	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return domain.RemuxFileMissing, nil
		}
		return "", fmt.Errorf("stat mkv file: %w", err)
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return domain.RemuxFileMissing, nil
	}
	if info.Size() <= 0 {
		return domain.RemuxFileCorrupted, nil
	}
	if expectedSize > 0 && info.Size() != expectedSize {
		return domain.RemuxFileCorrupted, nil
	}

	return checkEBMLHeader(path)
}

func checkEBMLHeader(path string) (domain.RemuxFileStatus, error) {
	//nolint:gosec // G304: read-only проверка целостности целевого MKV-файла по пути из плана сборки
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return domain.RemuxFileMissing, nil
		}
		return "", fmt.Errorf("open mkv file: %w", err)
	}
	defer func() {
		_ = f.Close()
	}()

	var header [ebmlHeaderLen]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return domain.RemuxFileCorrupted, nil
		}
		return "", fmt.Errorf("read mkv header: %w", err)
	}
	if header != ebmlSignature {
		return domain.RemuxFileCorrupted, nil
	}

	return domain.RemuxFileIntact, nil
}
