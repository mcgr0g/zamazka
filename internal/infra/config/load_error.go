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
	errNotRegular               = errors.New("not a regular file")
	errExpectedText             = errors.New("expected a string")
	errExpectedInteger          = errors.New("expected an integer")
	errRequiredValue            = errors.New("required value is missing or empty")
	errQBittorrentAddress       = errors.New("expected an http or https URL without userinfo, query, or fragment")
	errAPIVersion               = errors.New("expected v2 or v3")
	errCategoryName             = errors.New("expected a non-empty category without surrounding spaces")
	errCategoryPairConflict     = errors.New("pending and enriched categories must differ")
	errDuplicatePendingCategory = errors.New("pending categories must be unique")
	errAnimeStrategy            = errors.New("expected flat_rename or remux")
	errRemuxTag                 = errors.New("expected a non-empty tag without commas or surrounding spaces")
	errRedownloadStrategy       = errors.New("expected manual or auto")
	errPositiveDuration         = errors.New("expected a positive duration")
	errNonNegativeDuration      = errors.New("expected a non-negative duration")
	errNonNegativeMinutes       = errors.New("expected a non-negative number of minutes")
	errPositiveMinutes          = errors.New("expected a positive number of minutes")
	errWebPortRange             = errors.New("expected a port between 1 and 65535")
	errWebBasePath              = errors.New("expected empty, '/', or a safe ASCII path starting with '/'")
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
		return e.readReason()
	case StageParse:
		return "invalid TOML syntax"
	case StageDecode:
		return e.decodeReason()
	case StageValidate:
		return e.validateReason()
	default:
		return "configuration error"
	}
}

func (e *LoadError) readReason() string {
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
}

func (e *LoadError) decodeReason() string {
	switch {
	case e.Source == webPortEnv && errors.Is(e.Err, strconv.ErrRange):
		return "integer out of range"
	case e.Source == webPortEnv:
		return "expected an integer"
	case e.Source == qbitSSLIgnoreEnv || e.Source == extLookupEnabledEnv:
		return "expected a boolean"
	case e.Key == "qbittorrent.timeout" || e.Key == "qbittorrent.retry_delay" || e.Key == "external_lookup.timeout":
		return "expected a duration string such as 30s"
	case errors.Is(e.Err, errExpectedText):
		return errExpectedText.Error()
	case errors.Is(e.Err, errExpectedInteger):
		return errExpectedInteger.Error()
	default:
		return "incompatible setting type or format"
	}
}

func (e *LoadError) validateReason() string {
	switch {
	case errors.Is(e.Err, errQBittorrentAddress):
		return errQBittorrentAddress.Error()
	case errors.Is(e.Err, errAPIVersion):
		return errAPIVersion.Error()
	case errors.Is(e.Err, errCategoryName):
		return errCategoryName.Error()
	case errors.Is(e.Err, errCategoryPairConflict):
		return errCategoryPairConflict.Error()
	case errors.Is(e.Err, errDuplicatePendingCategory):
		return errDuplicatePendingCategory.Error()
	case errors.Is(e.Err, errAnimeStrategy):
		return errAnimeStrategy.Error()
	case errors.Is(e.Err, errRemuxTag):
		return errRemuxTag.Error()
	case errors.Is(e.Err, errRedownloadStrategy):
		return errRedownloadStrategy.Error()
	case errors.Is(e.Err, errPositiveDuration):
		return errPositiveDuration.Error()
	case errors.Is(e.Err, errNonNegativeDuration):
		return errNonNegativeDuration.Error()
	case errors.Is(e.Err, errNonNegativeMinutes):
		return errNonNegativeMinutes.Error()
	case errors.Is(e.Err, errPositiveMinutes):
		return errPositiveMinutes.Error()
	case errors.Is(e.Err, errWebPortRange):
		return errWebPortRange.Error()
	case errors.Is(e.Err, errWebBasePath):
		return errWebBasePath.Error()
	default:
		return errRequiredValue.Error()
	}
}
