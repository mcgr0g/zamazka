package remuxer

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/unicode"
)

func mustReadTestFile(t *testing.T, path string) []byte {
	t.Helper()
	//nolint:gosec // G304: чтение тестового файла во временном каталоге
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return data
}

func TestPrepareUTF8Subtitle_PassthroughWithoutCopy(t *testing.T) {
	t.Run("plain valid utf8", func(t *testing.T) {
		srcDir := t.TempDir()
		tempDir := t.TempDir()
		srcPath := filepath.Join(srcDir, "01.ass")
		content := []byte("[Script Info]\nTitle: Фрирен — 日本語\n")
		require.NoError(t, os.WriteFile(srcPath, content, 0600))

		outPath, err := prepareUTF8Subtitle(srcPath, "ru", "Commie", 0, tempDir)
		require.NoError(t, err)
		require.Equal(t, srcPath, outPath)

		entries, err := os.ReadDir(tempDir)
		require.NoError(t, err)
		require.Empty(t, entries)

		got := mustReadTestFile(t, srcPath)
		require.Equal(t, content, got)
	})

	t.Run("utf8 with bom", func(t *testing.T) {
		srcDir := t.TempDir()
		tempDir := t.TempDir()
		srcPath := filepath.Join(srcDir, "01.srt")
		content := append([]byte{0xEF, 0xBB, 0xBF}, []byte("1\n00:00:01,000 --> 00:00:02,000\nПривет\n")...)
		require.NoError(t, os.WriteFile(srcPath, content, 0600))

		outPath, err := prepareUTF8Subtitle(srcPath, "ru", "AniLibria", 1, tempDir)
		require.NoError(t, err)
		require.Equal(t, srcPath, outPath)

		entries, err := os.ReadDir(tempDir)
		require.NoError(t, err)
		require.Empty(t, entries)
	})

	t.Run("non-text subtitle extension", func(t *testing.T) {
		srcDir := t.TempDir()
		tempDir := t.TempDir()
		srcPath := filepath.Join(srcDir, "01.sup")
		content := []byte{0x50, 0x47, 0x00, 0xFF, 0xFE}
		require.NoError(t, os.WriteFile(srcPath, content, 0600))

		outPath, err := prepareUTF8Subtitle(srcPath, "en", "PGS", 0, tempDir)
		require.NoError(t, err)
		require.Equal(t, srcPath, outPath)

		entries, err := os.ReadDir(tempDir)
		require.NoError(t, err)
		require.Empty(t, entries)
	})
}

func TestPrepareUTF8Subtitle_ConvertsEncodings(t *testing.T) {
	win1251Bytes, err := charmap.Windows1251.NewEncoder().Bytes([]byte("Привет, мир!"))
	require.NoError(t, err)

	win1252Text := "Café — “hello”"
	win1252Bytes, err := charmap.Windows1252.NewEncoder().Bytes([]byte(win1252Text))
	require.NoError(t, err)

	// 0x98 ('˜') не определена в Windows-1251, но определена в Windows-1252.
	win1252FallbackText := "˜ Café"
	win1252FallbackBytes, err := charmap.Windows1252.NewEncoder().Bytes([]byte(win1252FallbackText))
	require.NoError(t, err)

	shiftJISBytes, err := japanese.ShiftJIS.NewEncoder().Bytes([]byte("日本語の字幕"))
	require.NoError(t, err)

	utf16LEBOM, err := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().Bytes([]byte("Привет UTF16LE"))
	require.NoError(t, err)

	utf16BEBOM, err := unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewEncoder().Bytes([]byte("Hello UTF16BE"))
	require.NoError(t, err)

	utf16LENoBOM, err := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM).NewEncoder().Bytes([]byte("ASCII UTF16LE NoBOM"))
	require.NoError(t, err)

	tests := []struct {
		name     string
		fileName string
		language string
		group    string
		idx      int
		raw      []byte
		wantUTF8 string
	}{
		{
			name:     "windows-1251 for ru",
			fileName: "ep01.ass",
			language: "ru",
			group:    "AniLibria",
			idx:      0,
			raw:      win1251Bytes,
			wantUTF8: "Привет, мир!",
		},
		{
			name:     "windows-1252 for en",
			fileName: "ep01.srt",
			language: "en",
			group:    "HorribleSubs",
			idx:      1,
			raw:      win1252Bytes,
			wantUTF8: win1252Text,
		},
		{
			name:     "windows-1251 fallback to windows-1252",
			fileName: "ep01.vtt",
			language: "ru",
			group:    "FallbackGroup",
			idx:      2,
			raw:      win1252FallbackBytes,
			wantUTF8: win1252FallbackText,
		},
		{
			name:     "shift-jis for ja",
			fileName: "ep01.ssa",
			language: "ja",
			group:    "JPSubs",
			idx:      3,
			raw:      shiftJISBytes,
			wantUTF8: "日本語の字幕",
		},
		{
			name:     "utf-16 le with bom",
			fileName: "ep01.ass",
			language: "ru",
			group:    "StudioLE",
			idx:      4,
			raw:      utf16LEBOM,
			wantUTF8: "Привет UTF16LE",
		},
		{
			name:     "utf-16 be with bom",
			fileName: "ep01.srt",
			language: "en",
			group:    "StudioBE",
			idx:      5,
			raw:      utf16BEBOM,
			wantUTF8: "Hello UTF16BE",
		},
		{
			name:     "utf-16 le without bom",
			fileName: "ep01.srt",
			language: "en",
			group:    "StudioNoBOM",
			idx:      6,
			raw:      utf16LENoBOM,
			wantUTF8: "ASCII UTF16LE NoBOM",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srcDir := t.TempDir()
			tempDir := t.TempDir()
			srcPath := filepath.Join(srcDir, tc.fileName)
			require.NoError(t, os.WriteFile(srcPath, tc.raw, 0600))

			outPath, err := prepareUTF8Subtitle(srcPath, tc.language, tc.group, tc.idx, tempDir)
			require.NoError(t, err)
			require.NotEqual(t, srcPath, outPath)

			expectedOut := filepath.Join(tempDir, tc.group+"+"+strconv.Itoa(tc.idx), tc.fileName)
			require.Equal(t, expectedOut, outPath)

			converted := mustReadTestFile(t, outPath)
			require.True(t, utf8.Valid(converted))
			require.NotContains(t, converted, byte(0))
			require.Equal(t, tc.wantUTF8, string(converted))

			// Исходный файл не должен изменяться.
			originalAfter := mustReadTestFile(t, srcPath)
			require.Equal(t, tc.raw, originalAfter)
		})
	}
}

func TestPrepareUTF8Subtitle_UniqueSubdirsAndSanitization(t *testing.T) {
	srcDir := t.TempDir()
	tempDir := t.TempDir()

	raw1, err := charmap.Windows1251.NewEncoder().Bytes([]byte("Первая группа"))
	require.NoError(t, err)
	raw2, err := charmap.Windows1251.NewEncoder().Bytes([]byte("Вторая группа"))
	require.NoError(t, err)
	raw3, err := charmap.Windows1251.NewEncoder().Bytes([]byte("Третья группа"))
	require.NoError(t, err)

	src1 := filepath.Join(srcDir, "g1", "01.ass")
	src2 := filepath.Join(srcDir, "g2", "01.ass")
	src3 := filepath.Join(srcDir, "g3", "01.ass")
	require.NoError(t, os.MkdirAll(filepath.Dir(src1), 0750))
	require.NoError(t, os.MkdirAll(filepath.Dir(src2), 0750))
	require.NoError(t, os.MkdirAll(filepath.Dir(src3), 0750))
	require.NoError(t, os.WriteFile(src1, raw1, 0600))
	require.NoError(t, os.WriteFile(src2, raw2, 0600))
	require.NoError(t, os.WriteFile(src3, raw3, 0600))

	out1, err := prepareUTF8Subtitle(src1, "ru", "Group/A:1", 0, tempDir)
	require.NoError(t, err)
	out2, err := prepareUTF8Subtitle(src2, "ru", "Group/A:1", 1, tempDir)
	require.NoError(t, err)
	out3, err := prepareUTF8Subtitle(src3, "ru", "..", 2, tempDir)
	require.NoError(t, err)

	require.Equal(t, filepath.Join(tempDir, "Group_A_1+0", "01.ass"), out1)
	require.Equal(t, filepath.Join(tempDir, "Group_A_1+1", "01.ass"), out2)
	require.Equal(t, filepath.Join(tempDir, "track+2", "01.ass"), out3)
	require.NotEqual(t, out1, out2)

	b1 := mustReadTestFile(t, out1)
	require.Equal(t, "Первая группа", string(b1))

	b2 := mustReadTestFile(t, out2)
	require.Equal(t, "Вторая группа", string(b2))

	b3 := mustReadTestFile(t, out3)
	require.Equal(t, "Третья группа", string(b3))
}

func TestPrepareUTF8Subtitle_MissingFileReturnsError(t *testing.T) {
	tempDir := t.TempDir()
	_, err := prepareUTF8Subtitle(filepath.Join(t.TempDir(), "missing.ass"), "ru", "Group", 0, tempDir)
	require.Error(t, err)
	require.ErrorIs(t, err, os.ErrNotExist)
}
