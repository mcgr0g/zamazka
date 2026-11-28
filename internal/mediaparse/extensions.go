package mediaparse

import "strings"

// VideoExtensions возвращает список настроенных видео-расширений с точкой.
func (e *Engine) VideoExtensions() []string {
	return e.appendDot(e.cfg.Extensions.Extensions.Video)
}

// AudioExtensions возвращает список настроенных аудио-расширений с точкой.
func (e *Engine) AudioExtensions() []string {
	return e.appendDot(e.cfg.Extensions.Extensions.Audio)
}

// SubtitleExtensions возвращает список настроенных расширений субтитров с точкой.
func (e *Engine) SubtitleExtensions() []string {
	return e.appendDot(e.cfg.Extensions.Extensions.Subtitles)
}

func (e *Engine) appendDot(exts []string) []string {
	res := make([]string, len(exts))
	for i, ext := range exts {
		if !strings.HasPrefix(ext, ".") {
			res[i] = "." + strings.ToLower(ext)
		} else {
			res[i] = strings.ToLower(ext)
		}
	}
	return res
}
