package domain

import (
	"path"
	"sort"
	"strings"
)

// DiagnosticSnapshotSchemaVersion задаёт текущую версию формата диагностических снимков анализа.
const DiagnosticSnapshotSchemaVersion = 2

const (
	snapshotRootDir         = "."
	snapshotSampleHeadCount = 2
	snapshotSampleTailCount = 1
	snapshotMaxUncollapsed  = snapshotSampleHeadCount + snapshotSampleTailCount
	snapshotPriorityUnknown = 5
	snapshotPriorityOther   = 4
	snapshotPriorityExtra   = 3
	snapshotPriorityTrack   = 2
	snapshotPriorityPrimary = 1
	snapshotPriorityUnrec   = 0

	episodeSnapshotPatternNotes = "Сопоставление без учёта регистра с начала имени файла (без пути); хвост .*$ добавляется автоматически; %t нежадный (.+?), %* жадный (.*); %e допускает суффикс ревизии (например, 08v2)."
	movieSnapshotPatternNotes   = "Сопоставление без учёта регистра с начала имени файла (без пути); хвост .*$ добавляется автоматически; %t нежадный (.+?), %* жадный (.*)."
)

// SnapshotPlaceholderRule описывает правило трансляции одного плейсхолдера паттерна в диагностическом снимке.
type SnapshotPlaceholderRule struct {
	Token       string `json:"token"`
	Group       string `json:"group,omitempty"`
	Pattern     string `json:"pattern"`
	Description string `json:"description"`
}

// SnapshotDirectorySample представляет компактную сводку файлов в разрезе (каталог, роль, расширение).
type SnapshotDirectorySample struct {
	Dir       string   `json:"dir"`
	Role      string   `json:"role"`
	Ext       string   `json:"ext,omitempty"`
	Count     int      `json:"count"`
	Samples   []string `json:"samples"`
	Truncated bool     `json:"truncated,omitempty"`
}

// SnapshotFontsSummary хранит свёрнутую сводку файлов шрифтов без перечисления каждого файла.
type SnapshotFontsSummary struct {
	Count       int      `json:"count"`
	Directories []string `json:"directories,omitempty"`
}

// SnapshotSampleInput задаёт путь и роль файла для построения directory_samples.
type SnapshotSampleInput struct {
	Path string
	Role string
}

// DetectSnapshotCommonRoot возвращает общий первый сегмент пути, если все непустые пути лежат в одной корневой папке.
func DetectSnapshotCommonRoot(paths []string) string {
	var common string
	for i := range paths {
		norm := NormalizeSnapshotPath(paths[i])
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

// RelativeSnapshotPath возвращает нормализованный путь файла без общего корневого каталога.
func RelativeSnapshotPath(rawPath, commonRoot string) string {
	norm := NormalizeSnapshotPath(rawPath)
	if norm == "" {
		return ""
	}
	if commonRoot != "" {
		prefix := commonRoot + "/"
		if strings.HasPrefix(norm, prefix) {
			return strings.TrimPrefix(norm, prefix)
		}
	}
	return norm
}

// BuildSnapshotDirectorySamples группирует файлы по (dir, role, ext) и оставляет первые 2 и последний файл при count > 3.
func BuildSnapshotDirectorySamples(files []SnapshotSampleInput, commonRoot string) []SnapshotDirectorySample {
	if len(files) == 0 {
		return nil
	}

	type sampleKey struct {
		dir  string
		role string
		ext  string
	}

	grouped := make(map[sampleKey][]string)
	for i := range files {
		rel := RelativeSnapshotPath(files[i].Path, commonRoot)
		if rel == "" {
			continue
		}
		dir := path.Dir(rel)
		if dir == "" {
			dir = snapshotRootDir
		}
		base := path.Base(rel)
		ext := strings.ToLower(path.Ext(base))
		key := sampleKey{
			dir:  dir,
			role: files[i].Role,
			ext:  ext,
		}
		grouped[key] = append(grouped[key], base)
	}

	if len(grouped) == 0 {
		return nil
	}

	out := make([]SnapshotDirectorySample, 0, len(grouped))
	for key, names := range grouped {
		sort.Strings(names)
		samples := names
		truncated := false
		if len(names) > snapshotMaxUncollapsed {
			samples = make([]string, 0, snapshotMaxUncollapsed)
			samples = append(samples, names[:snapshotSampleHeadCount]...)
			samples = append(samples, names[len(names)-snapshotSampleTailCount:]...)
			truncated = true
		}
		out = append(out, SnapshotDirectorySample{
			Dir:       key.dir,
			Role:      key.role,
			Ext:       key.ext,
			Count:     len(names),
			Samples:   samples,
			Truncated: truncated,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		pi := snapshotRolePriority(out[i].Role)
		pj := snapshotRolePriority(out[j].Role)
		if pi != pj {
			return pi < pj
		}
		if out[i].Dir != out[j].Dir {
			return out[i].Dir < out[j].Dir
		}
		if out[i].Ext != out[j].Ext {
			return out[i].Ext < out[j].Ext
		}
		return out[i].Role < out[j].Role
	})

	return out
}

func snapshotRolePriority(role string) int {
	switch role {
	case string(AnimeFileRoleUnrecognized):
		return snapshotPriorityUnrec
	case string(AnimeFileRoleMain), string(AnimeFileRoleSkip):
		return snapshotPriorityPrimary
	case string(AnimeFileRoleAudio), string(AnimeFileRoleSubtitles), string(AnimeFileRoleUnmatchedTrack), string(SeriesFileRoleAuxiliaryMedia):
		return snapshotPriorityTrack
	case string(AnimeFileRoleExtra):
		return snapshotPriorityExtra
	case string(AnimeFileRolePoster), string(AnimeFileRoleIgnoredNonMedia):
		return snapshotPriorityOther
	default:
		return snapshotPriorityUnknown
	}
}

// BuildSnapshotFontsSummary сворачивает пути шрифтов в счётчик и отсортированный список каталогов.
func BuildSnapshotFontsSummary(fontPaths []string, commonRoot string) *SnapshotFontsSummary {
	if len(fontPaths) == 0 {
		return nil
	}
	dirSet := make(map[string]struct{})
	for i := range fontPaths {
		rel := RelativeSnapshotPath(fontPaths[i], commonRoot)
		if rel == "" {
			dirSet[snapshotRootDir] = struct{}{}
			continue
		}
		dir := path.Dir(rel)
		if dir == "" {
			dir = snapshotRootDir
		}
		dirSet[dir] = struct{}{}
	}
	dirs := make([]string, 0, len(dirSet))
	for dir := range dirSet {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	return &SnapshotFontsSummary{
		Count:       len(fontPaths),
		Directories: dirs,
	}
}

func snapshotTitlePlaceholder(description string) SnapshotPlaceholderRule {
	return SnapshotPlaceholderRule{
		Token:       "%t",
		Group:       "title",
		Pattern:     "(.+?)",
		Description: description,
	}
}

func snapshotSeasonPlaceholder() SnapshotPlaceholderRule {
	return SnapshotPlaceholderRule{
		Token:       "%s",
		Group:       "season",
		Pattern:     `(\d+)`,
		Description: "Номер сезона",
	}
}

func snapshotEpisodePlaceholder() SnapshotPlaceholderRule {
	return SnapshotPlaceholderRule{
		Token:       "%e",
		Group:       "episode",
		Pattern:     `(\d+)(?:v\d+)?`,
		Description: "Номер серии (обязателен)",
	}
}

func snapshotVersionPlaceholder() SnapshotPlaceholderRule {
	return SnapshotPlaceholderRule{
		Token:       "%v",
		Group:       "version",
		Pattern:     "(.+)",
		Description: "Версия или издание",
	}
}

func snapshotWildcardPlaceholder() SnapshotPlaceholderRule {
	return SnapshotPlaceholderRule{
		Token:       "%*",
		Pattern:     ".*",
		Description: "Произвольный фрагмент",
	}
}

// AnimeSnapshotPlaceholders возвращает справку по плейсхолдерам аниме для диагностического снимка.
func AnimeSnapshotPlaceholders() []SnapshotPlaceholderRule {
	return []SnapshotPlaceholderRule{
		snapshotTitlePlaceholder("Название аниме"),
		snapshotSeasonPlaceholder(),
		snapshotEpisodePlaceholder(),
		{
			Token:       "%g",
			Group:       "group",
			Pattern:     "(.+)",
			Description: "Аниме-группа",
		},
		snapshotVersionPlaceholder(),
		snapshotWildcardPlaceholder(),
	}
}

// AnimeSnapshotPatternNotes возвращает краткое пояснение правил сопоставления паттернов аниме.
func AnimeSnapshotPatternNotes() string {
	return episodeSnapshotPatternNotes
}

// SeriesSnapshotPlaceholders возвращает справку по плейсхолдерам сериалов для диагностического снимка.
func SeriesSnapshotPlaceholders() []SnapshotPlaceholderRule {
	return []SnapshotPlaceholderRule{
		snapshotTitlePlaceholder("Название сериала"),
		snapshotSeasonPlaceholder(),
		snapshotEpisodePlaceholder(),
		snapshotVersionPlaceholder(),
		snapshotWildcardPlaceholder(),
	}
}

// SeriesSnapshotPatternNotes возвращает краткое пояснение правил сопоставления паттернов сериалов.
func SeriesSnapshotPatternNotes() string {
	return episodeSnapshotPatternNotes
}

// MovieSnapshotPlaceholders возвращает справку по плейсхолдерам фильмов для диагностического снимка.
func MovieSnapshotPlaceholders() []SnapshotPlaceholderRule {
	return []SnapshotPlaceholderRule{
		snapshotTitlePlaceholder("Название фильма"),
		{
			Token:       "%y",
			Group:       "year",
			Pattern:     `(\d{4})`,
			Description: "Год выхода (4 цифры)",
		},
		snapshotVersionPlaceholder(),
		snapshotWildcardPlaceholder(),
	}
}

// MovieSnapshotPatternNotes возвращает краткое пояснение правил сопоставления паттернов фильмов.
func MovieSnapshotPatternNotes() string {
	return movieSnapshotPatternNotes
}
