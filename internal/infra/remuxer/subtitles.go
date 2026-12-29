package remuxer

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	textunicode "golang.org/x/text/encoding/unicode"
)

const (
	convertedSubtitleDirPerms = 0o750
	convertedSubtitlePerms    = 0600
	defaultGroupSegment       = "track"
	isoLangEnglish            = "eng"
	isoLangJapanese           = "jpn"
)

var (
	utf16LEBOM       = []byte{0xFF, 0xFE}
	utf16BEBOM       = []byte{0xFE, 0xFF}
	utf8RuneErrorSeq = []byte(string(utf8.RuneError))
)

type subtitleDecodeResult struct {
	data      []byte
	converted bool
}

// prepareUTF8Subtitle проверяет кодировку текстовых субтитров и при необходимости
// перекодирует их в UTF-8 во временный подкаталог <tempSubDir>/<group>+<idx>/<baseName>
// без изменения исходного файла. Уже валидный UTF-8 возвращается без копирования.
func prepareUTF8Subtitle(srcPath, language, group string, idx int, tempSubDir string) (string, error) {
	if !isTextSubtitleExt(filepath.Ext(srcPath)) {
		return srcPath, nil
	}

	//nolint:gosec // G304: путь к исходным субтитрам поступает из подтверждённого плана обработки
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return "", fmt.Errorf("read subtitle file %q: %w", srcPath, err)
	}

	res, err := decodeSubtitleToUTF8(data, language)
	if err != nil {
		return "", fmt.Errorf("decode subtitle file %q: %w", srcPath, err)
	}
	if !res.converted {
		return srcPath, nil
	}

	subDirName := fmt.Sprintf("%s+%d", sanitizeSubdirSegment(group), idx)
	outDir := filepath.Join(tempSubDir, subDirName)
	if mkErr := os.MkdirAll(outDir, convertedSubtitleDirPerms); mkErr != nil {
		return "", fmt.Errorf("create subtitle temp dir %q: %w", outDir, mkErr)
	}

	baseName := filepath.Base(srcPath)
	outPath := filepath.Join(outDir, baseName)
	if writeErr := os.WriteFile(outPath, res.data, convertedSubtitlePerms); writeErr != nil {
		return "", fmt.Errorf("write utf8 subtitle %q: %w", outPath, writeErr)
	}
	return outPath, nil
}

func isTextSubtitleExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".ass", ".ssa", ".srt", ".vtt":
		return true
	default:
		return false
	}
}

func decodeSubtitleToUTF8(data []byte, language string) (subtitleDecodeResult, error) {
	if bytes.HasPrefix(data, utf16LEBOM) {
		out, err := textunicode.UTF16(textunicode.LittleEndian, textunicode.UseBOM).NewDecoder().Bytes(data)
		return subtitleDecodeResult{data: out, converted: true}, err
	}
	if bytes.HasPrefix(data, utf16BEBOM) {
		out, err := textunicode.UTF16(textunicode.BigEndian, textunicode.UseBOM).NewDecoder().Bytes(data)
		return subtitleDecodeResult{data: out, converted: true}, err
	}

	hasNul := bytes.IndexByte(data, 0) >= 0
	if !hasNul && utf8.Valid(data) {
		return subtitleDecodeResult{converted: false}, nil
	}

	if hasNul {
		if res, ok, err := tryDecodeUTF16WithoutBOM(data); ok {
			return res, err
		}
	}

	return decodeSingleOrMultibyteSubtitle(data, language)
}

func tryDecodeUTF16WithoutBOM(data []byte) (res subtitleDecodeResult, matched bool, err error) {
	if len(data) < 2 || len(data)%2 != 0 {
		return subtitleDecodeResult{}, false, nil
	}

	var evenNuls, oddNuls int
	for i := 0; i < len(data); i += 2 {
		if data[i] == 0 {
			evenNuls++
		}
		if data[i+1] == 0 {
			oddNuls++
		}
	}

	switch {
	case oddNuls > evenNuls:
		out, decErr := textunicode.UTF16(textunicode.LittleEndian, textunicode.IgnoreBOM).NewDecoder().Bytes(data)
		return subtitleDecodeResult{data: out, converted: true}, true, decErr
	case evenNuls > oddNuls:
		out, decErr := textunicode.UTF16(textunicode.BigEndian, textunicode.IgnoreBOM).NewDecoder().Bytes(data)
		return subtitleDecodeResult{data: out, converted: true}, true, decErr
	default:
		return subtitleDecodeResult{}, false, nil
	}
}

func decodeSingleOrMultibyteSubtitle(data []byte, language string) (subtitleDecodeResult, error) {
	switch strings.ToLower(strings.TrimSpace(language)) {
	case "ja", "jp", isoLangJapanese, "jap", "japanese":
		out, err := japanese.ShiftJIS.NewDecoder().Bytes(data)
		return subtitleDecodeResult{data: out, converted: true}, err
	case "en", isoLangEnglish, "english":
		out, err := charmap.Windows1252.NewDecoder().Bytes(data)
		return subtitleDecodeResult{data: out, converted: true}, err
	default:
		out, err := charmap.Windows1251.NewDecoder().Bytes(data)
		if err != nil || (bytes.Contains(out, utf8RuneErrorSeq) && !bytes.Contains(data, utf8RuneErrorSeq)) {
			fallback, fallbackErr := charmap.Windows1252.NewDecoder().Bytes(data)
			if fallbackErr == nil && !bytes.Contains(fallback, utf8RuneErrorSeq) {
				return subtitleDecodeResult{data: fallback, converted: true}, nil
			}
			if err != nil {
				return subtitleDecodeResult{}, err
			}
		}
		return subtitleDecodeResult{data: out, converted: true}, nil
	}
}

func sanitizeSubdirSegment(group string) string {
	trimmed := strings.TrimSpace(group)
	if trimmed == "" {
		return defaultGroupSegment
	}

	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		switch {
		case unicode.IsControl(r), strings.ContainsRune(`/\:*?"<>|`, r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}

	cleaned := strings.TrimSpace(b.String())
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return defaultGroupSegment
	}
	return cleaned
}
