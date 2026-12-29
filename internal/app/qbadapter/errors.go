package qbadapter

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"

	qbtypes "zamazka/internal/infra/qbittorrent/types"
)

type errorKind int

const (
	errKindNone errorKind = iota
	errKindAuth
	errKindTimeout
	errKindUnavailable
	errKindNotFound
	errKindRejected
)

type errorSentinels struct {
	auth        error
	timeout     error
	unavailable error
	notFound    error
	rejected    error
}

func classifyQBError(err error) errorKind {
	if err == nil {
		return errKindNone
	}

	var authErr *qbtypes.AuthError
	if errors.As(err, &authErr) {
		return errKindAuth
	}

	var connErr *qbtypes.ConnectionError
	if errors.As(err, &connErr) {
		if connErr.Kind == qbtypes.ConnectionTimeout {
			return errKindTimeout
		}
		return errKindUnavailable
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return errKindTimeout
	}
	if errors.Is(err, context.Canceled) {
		return errKindUnavailable
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return errKindTimeout
		}
		return errKindUnavailable
	}

	var apiErr *qbtypes.APIStatusError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return errKindNotFound
	}

	return errKindRejected
}

func mapQBError(err error, s *errorSentinels) error {
	if err == nil {
		return nil
	}
	safeErr := safeQBError{err: err}
	if s == nil {
		return safeErr
	}

	var sentinel error
	switch classifyQBError(err) {
	case errKindAuth:
		sentinel = firstNonNilErr(s.auth, s.unavailable)
	case errKindTimeout:
		sentinel = firstNonNilErr(s.timeout, s.unavailable)
	case errKindUnavailable:
		sentinel = s.unavailable
	case errKindNotFound:
		sentinel = firstNonNilErr(s.notFound, s.rejected)
	case errKindRejected:
		sentinel = s.rejected
	case errKindNone:
		return nil
	}

	if sentinel == nil {
		return safeErr
	}
	return fmt.Errorf("%w: %w", sentinel, safeErr)
}

func firstNonNilErr(primary, fallback error) error {
	if primary != nil {
		return primary
	}
	return fallback
}

// safeQBError скрывает сырой текст ответа клиента от пользовательских
// ошибок, сохраняя исходную причину для errors.As/errors.Is.
type safeQBError struct {
	err error
}

func (e safeQBError) Error() string {
	if e.err == nil {
		return "qbittorrent client error"
	}
	var authErr *qbtypes.AuthError
	if errors.As(e.err, &authErr) {
		return "qbittorrent authentication failed"
	}
	var connErr *qbtypes.ConnectionError
	if errors.As(e.err, &connErr) {
		switch connErr.Kind {
		case qbtypes.ConnectionTimeout:
			return "qbittorrent connection timed out"
		case qbtypes.ConnectionTLS:
			return "qbittorrent TLS connection failed"
		default:
			return "qbittorrent network connection failed"
		}
	}
	if errors.Is(e.err, context.DeadlineExceeded) {
		return "qbittorrent request timed out"
	}
	if errors.Is(e.err, context.Canceled) {
		return "qbittorrent request canceled"
	}
	return "qbittorrent request failed"
}

func (e safeQBError) Unwrap() error {
	return e.err
}
