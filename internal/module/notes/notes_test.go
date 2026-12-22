package notes

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/module/moduletest"
	"github.com/veqri/veqri/internal/proto"
)

func open(t *testing.T) (*Module, *moduletest.Bus) {
	t.Helper()
	bus := &moduletest.Bus{}
	return New(moduletest.Store(t), bus, &moduletest.Settings{Lang: proto.Russian}), bus
}

func add(t *testing.T, m *Module, text string) (id string) {
	t.Helper()
	receipt, err := m.AddNote(t.Context(), text)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(receipt.Open.ID, "notes/")
}

func view(t *testing.T, m *Module, path string) proto.View {
	t.Helper()
	v, err := m.View(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func code(err error) proto.Code {
	if known, ok := errors.AsType[*proto.Error](err); ok {
		return known.Code
	}
	return ""
}

func TestSearchFindsOtherForms(t *testing.T) {
	m, _ := open(t)
	for _, text := range []string{
		"Записаться к врачу до пятницы",
		"Рецепт: мёд, лимон и имбирь",
		"Лена любит зелёный чай",
		"Код от подъезда 4512",
		"Идеи для подарка маме",
		"Рынок открыт до пяти",
		"Окно в спальне не закрывается",
		"Две чашки и сумки взять на дачу",
		"Meeting room is on the third floor",
	} {
		add(t, m, text)
	}
	for query, want := range map[string]string{
		"врача":                   "Записаться к врачу до пятницы",
		"заметка про врачей":      "Записаться к врачу до пятницы",
		"медом":                   "Рецепт: мёд, лимон и имбирь",
		"что любит Лена":          "Лена любит зелёный чай",
		"зеленого чая":            "Лена любит зелёный чай",
		"подарок":                 "Идеи для подарка маме",
		"рынки":                   "Рынок открыт до пяти",
		"окон":                    "Окно в спальне не закрывается",
		"чашек":                   "Две чашки и сумки взять на дачу",
		"сумок":                   "Две чашки и сумки взять на дачу",
		"4512":                    "Код от подъезда 4512",
		"meetings":                "Meeting room is on the third floor",
		"Лене подарить лимон":     "", // some of the words: both notes
		`врача" OR rowid:* NEAR(`: "Записаться к врачу до пятницы",
		"космос":                  "",
		"!!!":                     "",
	} {
		found, err := m.search(t.Context(), query, 10)
		if err != nil {
			t.Errorf("%q: %v", query, err)
			continue
		}
		if query == "Лене подарить лимон" {
			if len(found) != 2 {
				t.Errorf("%q found %d", query, len(found))
			}
			continue
		}
		if want == "" && len(found) != 0 || want != "" && (len(found) != 1 || found[0].Text != want) {
			t.Errorf("%q found %v", query, found)
		}
	}
	if all, err := m.search(t.Context(), "", 3); err != nil || len(all) != 3 || !strings.HasPrefix(all[0].Text, "Meeting") {
		t.Errorf("newest: %v %v", all, err)
	}
}

func TestTalkSavesOrFinds(t *testing.T) {
	m, bus := open(t)
	for said, want := range map[string]string{
		"запиши, что ключи у соседа": "Ключи у соседа",
		"купить молоко":              "Купить молоко",
		"новая заметка: идея":        "Идея",
		"заметки на полях":           "Заметки на полях",
		"take a note call the bank":  "Call the bank",
	} {
		result, err := m.Talk(t.Context(), proto.VoiceContext{Path: "notes"}, said)
		if err != nil || result.Receipt == nil || result.Text != said {
			t.Errorf("%q: %+v %v", said, result, err)
			continue
		}
		if got := view(t, m, result.Receipt.Open.ID).Body; got != want {
			t.Errorf("%q saved %q", said, got)
		}
	}
	if got := bus.Changes(); !slices.Contains(got, "view:notes") || !slices.Contains(got, "modules") {
		t.Errorf("changed %v", got)
	}
	for _, said := range []string{"Найди заметку про ключи.", "Что я записывал про ключи?", "What did I write about ключи?"} {
		result, err := m.Talk(t.Context(), proto.VoiceContext{Path: "notes"}, said)
		if err != nil || result.Open == nil || result.Open.ID != "notes/find/ключи" {
			t.Fatalf("%q: %+v %v", said, result, err)
		}
		if rows := view(t, m, result.Open.ID).Rows; len(rows) != 1 || rows[0].Title != "Ключи у соседа" {
			t.Errorf("%q found %+v", said, rows)
		}
	}
	for _, said := range []string{"", "  ", "запиши"} {
		if _, err := m.Talk(t.Context(), proto.VoiceContext{Path: "notes"}, said); code(err) != proto.BadRequest {
			t.Errorf("%q: %v", said, err)
		}
	}
	if _, err := m.AddNote(t.Context(), strings.Repeat("я", maxText+1)); code(err) != proto.BadRequest {
		t.Errorf("too long: %v", err)
	}
}

func TestDeleteCanBeUndoneForTenMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, bus, settings := moduletest.Store(t), &moduletest.Bus{}, &moduletest.Settings{Lang: proto.Russian}
		m := New(db, bus, settings)
		id := add(t, m, "Ключи у соседа")
		remove := proto.ViewAct{Path: "notes/" + id, Action: "delete"}
		if actions := view(t, m, "notes/"+id).Actions; len(actions) != 1 || !actions[0].Confirm {
			t.Errorf("deleting asks nothing: %+v", actions)
		}
		outcome, err := m.Act(t.Context(), remove)
		if err != nil || outcome.Open != "notes" {
			t.Fatalf("%+v %v", outcome, err)
		}
		if _, err := m.Act(t.Context(), remove); code(err) != proto.NotFound {
			t.Errorf("deleted twice: %v", err)
		}
		if _, err := m.View(t.Context(), "notes/"+id); code(err) != proto.NotFound {
			t.Errorf("still there: %v", err)
		}

		// The core restarts in between.
		m = New(db, bus, settings)
		time.Sleep(9 * time.Minute)
		if actions := view(t, m, "notes").Actions; len(actions) != 1 || actions[0].ID != "undo" {
			t.Fatalf("no undo: %+v", actions)
		}
		undo := proto.ViewAct{Path: "notes", Action: "undo"}
		if _, err := m.Act(t.Context(), undo); err != nil {
			t.Fatal(err)
		}
		if got := view(t, m, "notes/"+id).Body; got != "Ключи у соседа" {
			t.Errorf("restored %q", got)
		}
		if found, _ := m.search(t.Context(), "ключ", 10); len(found) != 1 {
			t.Errorf("search finds %d", len(found))
		}
		if _, err := m.Act(t.Context(), undo); code(err) != proto.Expired {
			t.Errorf("undone twice: %v", err)
		}

		if _, err := m.Act(t.Context(), remove); err != nil {
			t.Fatal(err)
		}
		time.Sleep(11 * time.Minute)
		if _, err := m.Act(t.Context(), undo); code(err) != proto.Expired {
			t.Errorf("undone too late: %v", err)
		}
		if found, err := db.Get(t.Context(), undoKey, &deleted{}); found || err != nil {
			t.Errorf("the deleted text is still stored: %v", err)
		}
	})
}

func TestMarkdownHoldsAllNotes(t *testing.T) {
	m, _ := open(t)
	add(t, m, "Buy lamp oil")
	add(t, m, "Paint\nthe door")
	got, err := m.Markdown(t.Context())
	if err != nil || strings.Count(got, "\n## ") != 2 || strings.Index(got, "Buy lamp oil") > strings.Index(got, "Paint\nthe door") {
		t.Errorf("%v\n%s", err, got)
	}
}

func TestListShowsNewestFirst(t *testing.T) {
	m, _ := open(t)
	empty := view(t, m, "notes")
	if len(empty.Rows) != 0 || empty.Empty == "" || empty.Talk == "" || empty.Status != "" {
		t.Errorf("empty: %+v", empty)
	}
	if err := m.insert(t.Context(), m.store.DB(), note{ID: "old", Text: "Старая\nвторая строка", Created: time.Now().AddDate(0, 0, -1)}); err != nil {
		t.Fatal(err)
	}
	add(t, m, "Новая")
	rows := view(t, m, "notes").Rows
	if len(rows) != 2 || rows[0].Title != "Новая" || rows[1].Title != "Старая" || rows[1].Meta != "вчера" || rows[1].Open != "notes/old" {
		t.Errorf("rows %+v", rows)
	}
	if info := m.Info(t.Context()); info.ID != "notes" || info.Glance != "2" {
		t.Errorf("info %+v", info)
	}
}

func TestTools(t *testing.T) {
	m, _ := open(t)
	tools := map[string]core.Tool{}
	for _, tool := range m.Tools() {
		tools[tool.Name] = tool
		var schema struct{ Type string }
		if err := json.Unmarshal(tool.Schema, &schema); err != nil || schema.Type != "object" {
			t.Errorf("%s: schema %v", tool.Name, err)
		}
	}
	call := func(name, args string) string {
		t.Helper()
		result, err := tools[name].Call(context.Background(), json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		return result.Text
	}
	if got := call("note_add", `{"text":"Размер обуви 42"}`); got != "The note is saved." {
		t.Error(got)
	}
	if got := call("note_add", `{"text":" "}`); !strings.HasPrefix(got, "Not saved") {
		t.Error(got)
	}
	if got := call("notes_search", `{"query":"размер обувь"}`); !strings.Contains(got, "Размер обуви 42") {
		t.Error(got)
	}
	if got := call("notes_search", ``); !strings.Contains(got, "Размер обуви 42") {
		t.Error(got)
	}
	if got := call("notes_search", `[]`); !strings.Contains(got, "not valid") {
		t.Error(got)
	}
}

var _ interface {
	core.Module
	core.Viewer
	core.Talker
	core.Tooler
} = (*Module)(nil)
