package model

import (
	"errors"
	"fmt"
	"net/http"
)

const (
	ErrInvalidRequest     = "invalid_request"
	ErrInvalidParent      = "invalid_parent"
	ErrInvalidResource    = "invalid_resource"
	ErrUnauthorized       = "unauthorized"
	ErrForbidden          = "forbidden"
	ErrNotFound           = "not_found"
	ErrAlreadyExists      = "already_exists"
	ErrAlreadyClaimed     = "already_claimed"
	ErrBlocked            = "blocked"
	ErrDependencyCycle    = "dependency_cycle"
	ErrDependencyConflict = "dependency_conflict"
	ErrRevisionConflict   = "revision_conflict"
	ErrPayloadTooLarge    = "payload_too_large"
	ErrStorageError       = "storage_error"
	ErrTransportError     = "transport_error"
	ErrUnavailable        = "unavailable"
	ErrUnusablePlan       = "unusable_plan"
)

type Error struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message == "" {
		return e.Code
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func NewError(code, msg string) *Error {
	return &Error{Code: code, Message: msg}
}

func ErrorWithDetails(code, msg string, details map[string]any) *Error {
	return &Error{Code: code, Message: msg, Details: details}
}

func AsError(err error) (*Error, bool) {
	var me *Error
	if errors.As(err, &me) && me != nil {
		return me, true
	}
	return nil, false
}

func HTTPStatus(code string) int {
	switch code {
	case ErrInvalidRequest, ErrInvalidParent, ErrInvalidResource:
		return http.StatusBadRequest
	case ErrUnauthorized:
		return http.StatusUnauthorized
	case ErrForbidden:
		return http.StatusForbidden
	case ErrNotFound:
		return http.StatusNotFound
	case ErrAlreadyExists, ErrAlreadyClaimed, ErrBlocked, ErrDependencyCycle, ErrDependencyConflict:
		return http.StatusConflict
	case ErrRevisionConflict:
		return http.StatusPreconditionFailed
	case ErrPayloadTooLarge:
		return http.StatusRequestEntityTooLarge
	case ErrUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	me, ok := AsError(err)
	if !ok {
		return 1
	}
	switch me.Code {
	case ErrInvalidRequest, ErrInvalidParent, ErrInvalidResource:
		return 2
	case ErrUnauthorized, ErrForbidden:
		return 3
	case ErrNotFound, ErrAlreadyExists, ErrAlreadyClaimed, ErrBlocked, ErrDependencyCycle, ErrDependencyConflict, ErrRevisionConflict:
		return 4
	default:
		return 1
	}
}
