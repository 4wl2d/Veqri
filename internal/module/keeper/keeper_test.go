package keeper

import (
	"testing"
	"time"

	"github.com/veqri/veqri/internal/module/moduletest"
	"github.com/veqri/veqri/internal/module/notes"
	"github.com/veqri/veqri/internal/module/reminders"
	"github.com/veqri/veqri/internal/proto"
)

func TestKeeps(t *testing.T) {
	db, bus, settings := moduletest.Store(t), &moduletest.Bus{}, &moduletest.Settings{Lang: proto.English}
	keeper := New(notes.New(db, bus, settings), reminders.New(db, bus, settings, &moduletest.Alerts{}))
	if receipt, err := keeper.AddNote(t.Context(), "The key is under the mat"); err != nil || receipt.Title != "Saved" {
		t.Errorf("%+v %v", receipt, err)
	}
	due := time.Now().Add(48 * time.Hour)
	receipt, err := keeper.AddReminder(t.Context(), "Return the books", &due)
	if err != nil || receipt.Detail != "Return the books" {
		t.Errorf("%+v %v", receipt, err)
	}
}
