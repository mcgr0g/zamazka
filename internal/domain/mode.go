package domain

// ProcessMode определяет режим разбора метаданных (автоматический или ручной).
type ProcessMode string

const (
	ModeAuto   ProcessMode = "auto"
	ModeManual ProcessMode = "manual"
)

func (m ProcessMode) String() string {
	return string(m)
}

// RedownloadStrategy определяет глобальную стратегию обработки перезагрузок.
type RedownloadStrategy string

const (
	RedownloadManual RedownloadStrategy = "manual"
	RedownloadAuto   RedownloadStrategy = "auto"
)

func (s RedownloadStrategy) String() string {
	return string(s)
}
