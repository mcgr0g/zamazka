package config

import (
	"errors"
	"os"
	"strconv"
)

// LoadStage identifies the operation that failed while loading settings.
type LoadStage string

const (
	StageRead     LoadStage = "read"
	StageParse    LoadStage = "parse"
	StageDecode   LoadStage = "decode"
	StageValidate LoadStage = "validate"

	// EmbeddedSource identifies the TOML bundled with the binary.
	EmbeddedSource = "embedded config.toml"
)

var (
	errNotRegular    = errors.New("not a regular file")
	errExpectedText  = errors.New("expected a string")
	errRequiredValue = errors.New("required value is missing or empty")
	errAnimeStrategy = errors.New("expected flat_rename or remux")
)

// LoadError describes a configuration failure without rendering the input.
// Err is the original cause: its text may contain values and must not be logged.
type LoadError struct {
	Stage  LoadStage
	Source string
	Key    string
	Err    error
}

func (e *LoadError) Unwrap() error { return e.Err }

func (e *LoadError) Error() string {
	message := string(e.Stage) + " config"
	if e.Source != "" {
		message += " " + strconv.Quote(e.Source)
	}
	if e.Key != "" {
		message += " (" + e.Key + ")"
	}
	return message + ": " + e.reason()
}

func (e *LoadError) reason() string {
	switch e.Stage {
	case StageRead:
		switch {
		case errors.Is(e.Err, os.ErrPermission):
			return "permission denied"
		case errors.Is(e.Err, os.ErrNotExist):
			return "file or link target not found"
		case errors.Is(e.Err, errNotRegular):
			return errNotRegular.Error()
		default:
			return "cannot read file"
		}
	case StageParse:
		return "invalid TOML syntax"
	case StageDecode:
		switch {
		case e.Source == "WEB_PORT" && errors.Is(e.Err, strconv.ErrRange):
			return "integer out of range"
		case e.Source == "WEB_PORT":
			return "expected an integer"
		case e.Key == "qbittorrent.timeout" || e.Key == "qbittorrent.retry_delay":
			return "expected a duration string such as 30s"
		case errors.Is(e.Err, errExpectedText):
			return errExpectedText.Error()
		default:
			return "incompatible setting type or format"
		}
	case StageValidate:
		if errors.Is(e.Err, errAnimeStrategy) {
			return errAnimeStrategy.Error()
		}
		return errRequiredValue.Error()
	default:
		return "configuration error"
	}
}
