package port

import (
	"context"
	"errors"

	"github.com/mushroomyuan/vpp-backend/gateway/domain/model"
)

var ErrCommandPublisherDisabled = errors.New("command event publisher: no event bus configured")

type CommandPublishPermanentError struct{ Err error }

func (e *CommandPublishPermanentError) Error() string { return e.Err.Error() }
func (e *CommandPublishPermanentError) Unwrap() error { return e.Err }

func NewCommandPublishPermanentError(err error) error {
	if err == nil {
		return nil
	}
	return &CommandPublishPermanentError{Err: err}
}

func IsPermanentCommandPublishError(err error) bool {
	var target *CommandPublishPermanentError
	return errors.As(err, &target)
}

type CommandEventPublisher interface {
	Enabled() bool
	PublishBatch(ctx context.Context, events []model.CommandOutboxEvent) ([]error, error)
	Close() error
}
