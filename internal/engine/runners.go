package engine

import (
	"context"
	"errors"

	"pk95proxapps/internal/jobs"
	"pk95proxapps/internal/store"
)

var errLater = errors.New("noch nicht umgezogen")

func (e *Engine) deployJob(context.Context, jobs.Job) error               { return errLater }
func (e *Engine) deployGivenUp(context.Context, jobs.Job, error)          {}
func (e *Engine) updateJob(context.Context, jobs.Job) error               { return errLater }
func (e *Engine) updateGivenUp(context.Context, jobs.Job, error)          {}
func (e *Engine) rollbackJob(context.Context, jobs.Job) error             { return errLater }
func (e *Engine) rollbackGivenUp(context.Context, jobs.Job, error)        {}
func (e *Engine) lookForUpdates(context.Context, *store.Deployment) error { return errLater }
