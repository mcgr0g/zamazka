package mediaparse

import (
	"path"
	"strconv"
	"strings"
)

// ParseStrategy описывает одно правило разбора имени раздачи без привязки к конфигурации.
type ParseStrategy struct {
	Name          string
	HasRootFolder bool
	FolderPattern string
	FilePattern   string
}

// MediaExtensions задаёт списки расширений для классификации файлов раздачи.
type MediaExtensions struct {
	Video     []string
	Audio     []string
	Subtitles []string
}

// PlaceholderDoc описывает поддерживаемый плейсхолдер паттерна для справки в интерфейсе.
type PlaceholderDoc struct {
	Token       string
	Description string
}

// FileClassification содержит результат разделения файлов раздачи по типам.
type FileClassification struct {
	VideoFiles     []string
	AuxiliaryMedia []string
	NonMediaFiles  []string
}

type mediaClassifier struct {
	extensions MediaExtensions
	videoExt   map[string]struct{}
	audioExt   map[string]struct{}
	subExt     map[string]struct{}
}

func newMediaClassifier(ext MediaExtensions) mediaClassifier {
	normExt := MediaExtensions{
		Video:     normalizeExtensionSlice(ext.Video),
		Audio:     normalizeExtensionSlice(ext.Audio),
		Subtitles: normalizeExtensionSlice(ext.Subtitles),
	}

	return mediaClassifier{
		extensions: normExt,
		videoExt:   toExtensionSet(normExt.Video),
		audioExt:   toExtensionSet(normExt.Audio),
		subExt:     toExtensionSet(normExt.Subtitles),
	}
}

func (c *mediaClassifier) extensionsCopy() MediaExtensions {
	return MediaExtensions{
		Video:     append([]string(nil), c.extensions.Video...),
		Audio:     append([]string(nil), c.extensions.Audio...),
		Subtitles: append([]string(nil), c.extensions.Subtitles...),
	}
}

func (c *mediaClassifier) classify(paths []string) FileClassification {
	var res FileClassification
	for _, rawPath := range paths {
		ext := normalizedPathExt(rawPath)
		if _, ok := c.videoExt[ext]; ok {
			res.VideoFiles = append(res.VideoFiles, rawPath)
			continue
		}
		if _, ok := c.audioExt[ext]; ok {
			res.AuxiliaryMedia = append(res.AuxiliaryMedia, rawPath)
			continue
		}
		if _, ok := c.subExt[ext]; ok {
			res.AuxiliaryMedia = append(res.AuxiliaryMedia, rawPath)
			continue
		}
		res.NonMediaFiles = append(res.NonMediaFiles, rawPath)
	}
	return res
}

func copyStrategies(strategies []ParseStrategy) []ParseStrategy {
	out := make([]ParseStrategy, len(strategies))
	copy(out, strategies)
	return out
}

func defaultPattern(strategies []ParseStrategy, fallback string) string {
	for _, st := range strategies {
		if pat := strings.TrimSpace(st.FilePattern); pat != "" {
			return pat
		}
		if pat := strings.TrimSpace(st.FolderPattern); pat != "" {
			return pat
		}
	}
	return fallback
}

func cleanExtractedField(raw string) string {
	replaced := strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(raw)
	return strings.Join(strings.Fields(replaced), " ")
}

func splitRootFolder(rawPath string) (root string, directChild bool) {
	slashPath := strings.ReplaceAll(rawPath, "\\", "/")
	slashPath = strings.TrimPrefix(slashPath, "./")
	slashPath = strings.Trim(slashPath, "/")
	parts := strings.Split(slashPath, "/")
	if len(parts) < 2 {
		return "", false
	}
	return parts[0], len(parts) == 2
}

func detectCommonRootFolder(paths []string) string {
	var commonRoot string
	for _, rawPath := range paths {
		root, _ := splitRootFolder(rawPath)
		if root == "" {
			return ""
		}
		if commonRoot == "" {
			commonRoot = root
			continue
		}
		if root != commonRoot {
			return ""
		}
	}
	return commonRoot
}

func baseNameWithExt(rawPath string) string {
	slashPath := strings.ReplaceAll(rawPath, "\\", "/")
	return path.Base(slashPath)
}

func baseNameWithoutExt(rawPath string) string {
	base := baseNameWithExt(rawPath)
	ext := path.Ext(base)
	if ext == "" {
		return base
	}
	return strings.TrimSuffix(base, ext)
}

func normalizedPathExt(rawPath string) string {
	return strings.ToLower(path.Ext(baseNameWithExt(rawPath)))
}

func normalizeExtensionSlice(exts []string) []string {
	out := make([]string, 0, len(exts))
	for _, ext := range exts {
		if norm := normalizeExt(ext); norm != "" {
			out = append(out, norm)
		}
	}
	return out
}

func normalizeExt(ext string) string {
	clean := strings.ToLower(strings.TrimSpace(ext))
	if clean == "" {
		return ""
	}
	if !strings.HasPrefix(clean, ".") {
		return "." + clean
	}
	return clean
}

func toExtensionSet(exts []string) map[string]struct{} {
	set := make(map[string]struct{}, len(exts))
	for _, ext := range exts {
		set[ext] = struct{}{}
	}
	return set
}

func sanitizeNameComponent(val string) string {
	replaced := strings.NewReplacer("/", " ", "\\", " ").Replace(val)
	return strings.Join(strings.Fields(replaced), " ")
}

func parseNonNegativeInt(raw string) (int, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}
