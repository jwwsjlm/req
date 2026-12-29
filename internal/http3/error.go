package http3

import (
	"errors"

	"github.com/quic-go/quic-go"
	wire "github.com/quic-go/quic-go/http3"
)

type Error = wire.Error
type ErrCode = wire.ErrCode

const (
	ErrCodeNoError                  = wire.ErrCodeNoError
	ErrCodeInternalError            = wire.ErrCodeInternalError
	ErrCodeStreamCreationError      = wire.ErrCodeStreamCreationError
	ErrCodeClosedCriticalStream     = wire.ErrCodeClosedCriticalStream
	ErrCodeFrameUnexpected          = wire.ErrCodeFrameUnexpected
	ErrCodeFrameError               = wire.ErrCodeFrameError
	ErrCodeExcessiveLoad            = wire.ErrCodeExcessiveLoad
	ErrCodeIDError                  = wire.ErrCodeIDError
	ErrCodeSettingsError            = wire.ErrCodeSettingsError
	ErrCodeMissingSettings          = wire.ErrCodeMissingSettings
	ErrCodeRequestRejected          = wire.ErrCodeRequestRejected
	ErrCodeRequestCanceled          = wire.ErrCodeRequestCanceled
	ErrCodeRequestIncomplete        = wire.ErrCodeRequestIncomplete
	ErrCodeMessageError             = wire.ErrCodeMessageError
	ErrCodeDatagramError            = wire.ErrCodeDatagramError
	ErrCodeQPACKDecompressionFailed = wire.ErrCodeQPACKDecompressionFailed
)

func maybeReplaceError(err error) error {
	if err == nil {
		return nil
	}

	var (
		e      Error
		strErr *quic.StreamError
		appErr *quic.ApplicationError
	)
	switch {
	default:
		return err
	case errors.As(err, &strErr):
		e.Remote = strErr.Remote
		e.ErrorCode = ErrCode(strErr.ErrorCode)
	case errors.As(err, &appErr):
		e.Remote = appErr.Remote
		e.ErrorCode = ErrCode(appErr.ErrorCode)
		e.ErrorMessage = appErr.ErrorMessage
	}
	return &e
}
