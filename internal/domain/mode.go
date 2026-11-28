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
