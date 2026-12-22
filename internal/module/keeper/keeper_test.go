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
	// A follow-up of a conversation names its time in words.
	receipt, err = keeper.AddReminder(t.Context(), "Call Ann tomorrow at nine", nil)
	if err != nil || receipt.Title != "I will remind you tomorrow at 09:00" || receipt.Detail != "Call Ann" {
		t.Errorf("%+v %v", receipt, err)
	}
}
