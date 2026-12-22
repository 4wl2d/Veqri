// Package keeper gives other parts one place to put what the owner wants to
// remember.
package keeper

import (
	"context"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/module/notes"
	"github.com/veqri/veqri/internal/module/reminders"
	"github.com/veqri/veqri/internal/proto"
)

type keeper struct {
	notes     *notes.Module
	reminders *reminders.Module
}

func New(notes *notes.Module, reminders *reminders.Module) core.Keeper {
	return keeper{notes, reminders}
}

func (k keeper) AddNote(ctx context.Context, text string) (proto.Receipt, error) {
	return k.notes.AddNote(ctx, text)
}

func (k keeper) AddReminder(ctx context.Context, text string, due *time.Time) (proto.Receipt, error) {
	return k.reminders.AddReminder(ctx, text, due)
}
