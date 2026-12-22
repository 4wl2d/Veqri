package voice

import (
	"testing"

	"github.com/veqri/veqri/internal/proto"
)

func TestAddressed(t *testing.T) {
	for _, c := range []struct{ text, to, rest string }{
		{"Клод, почини тесты", "claude", "Почини тесты"},
		{"клод почини тесты", "claude", "Почини тесты"},
		{"Клоуд. Почини тесты.", "claude", "Почини тесты."},
		{"Клауд, почини тесты", "claude", "Почини тесты"},
		{"Клот, почини тесты", "claude", "Почини тесты"},
		{"Клода попроси тесты починить", "claude", "Попроси тесты починить"},
		{"Claude — почини тесты", "claude", "Почини тесты"},
		{"Claude, fix the tests", "claude", "fix the tests"},
		{"Claud, fix the tests", "claude", "fix the tests"},
		{"Clod, fix the tests", "claude", "fix the tests"},
		{"Cloud, fix the tests", "claude", "fix the tests"},
		{"Cloud почини тесты", "claude", "Почини тесты"},
		{"Cloud Code, fix the tests", "claude", "fix the tests"},
		{"Claude Code почини main.go", "claude", "Почини main.go"},
		{"Клод код, почини тесты", "claude", "Почини тесты"},
		{"Клод, код почини", "claude", "Код почини"},
		{"Клод код ревью сделай", "claude", "Код ревью сделай"},
		{"Эй, Клод, почини тесты", "claude", "Почини тесты"},
		{"Окей Клод почини тесты", "claude", "Почини тесты"},
		{"Попроси Клода починить тесты", "claude", "Починить тесты"},
		{"Ask Claude to fix the tests", "claude", "fix the tests"},
		{"Э-э, Клод, почини тесты", "claude", "Почини тесты"},
		{"Эээ, Клод, почини тесты", "claude", "Почини тесты"},
		{"Эм... Клод, почини тесты", "claude", "Почини тесты"},
		{"Пожалуйста, Клод, почини тесты", "claude", "Почини тесты"},
		{"Давай, Кодекс, почини тесты", "codex", "Почини тесты"},
		{"Хорошо, Клод, почини тесты", "claude", "Почини тесты"},
		{"Значит, Клод, почини тесты", "claude", "Почини тесты"},
		{"Um, Claude, fix the tests", "claude", "fix the tests"},
		{"Uh, please, Codex, fix the tests", "codex", "fix the tests"},
		{"Hey Claude, fix the tests", "claude", "fix the tests"},

		{"Кодекс, почини тесты", "codex", "Почини тесты"},
		{"кодыкс почини тесты", "codex", "Почини тесты"},
		{"Кодэкс, почини тесты", "codex", "Почини тесты"},
		{"Котекс, почини тесты", "codex", "Почини тесты"},
		{"Код икс, почини тесты", "codex", "Почини тесты"},
		{"Ко декс почини тесты", "codex", "Почини тесты"},
		{"Codex, почини тесты", "codex", "Почини тесты"},
		{"Codex: npm test fails", "codex", "npm test fails"},
		{"Codecs, fix the tests", "codex", "fix the tests"},
		{"Code X, fix the tests", "codex", "fix the tests"},
		{"Kodeks, fix the tests", "codex", "fix the tests"},
		{"Скажи кодексу, чтобы он починил тесты", "codex", "Чтобы он починил тесты"},
		{"Tell Codex to fix the tests", "codex", "fix the tests"},
		{"Кодекс", "codex", ""},
		{"Ну, кодекс...", "codex", ""},

		{"Почини тесты, Клод", "", ""},
		{"Что делает Клод?", "", ""},
		{"Cloud storage is full", "", ""},
		{"Код не собирается", "", ""},
		{"Кодек не работает", "", ""},
		{"Клад нашли", "", ""},
		{"Клади трубку", "", ""},
		{"Code review tomorrow", "", ""},
		{"Close the window", "", ""},
		{"Слушай, что завтра?", "", ""},
		{"Окей", "", ""},
		{"Хорошо", "", ""},
		{"Please close the window", "", ""},
		{"", "", ""},
	} {
		to, rest, ok := addressed(c.text)
		if string(to) != c.to || rest != c.rest || ok != (c.to != "") {
			t.Errorf("%q: %q, %q, %v", c.text, to, rest, ok)
		}
	}
}

func TestAsProject(t *testing.T) {
	for _, c := range []struct {
		text, rest string
		want       bool
	}{
		{"Почини падение в саду", "Почини падение", true},
		{"В саду почини падение", "Почини падение", true},
		{"Почини в проекте сад падение", "Почини падение", true},
		{"In the garden project fix the crash", "Fix the crash", true},
		{"Fix the crash in garden.", "Fix the crash.", true},
		{"Почини страницу сада", "Почини страницу", false},
		{"Move the garden page to the top", "Move the page to the top", false},
		{"Почини калитку в саду у дома", "Почини калитку у дома", false},
		{"Fix garden", "Fix", false},
		{"Fix the crash", "Fix the crash", false},
		{"Проверь abc777def", "Проверь abc def", false}, // a cut inside a word adds one
		{"abc777def", "abc def", false},
		{"в саду", "", true},
	} {
		if got := asProject(c.text, c.rest); got != c.want {
			t.Errorf("%q without %q: %v", c.text, c.rest, got)
		}
	}
}

func TestPlace(t *testing.T) {
	for text, want := range map[string]proto.Link{
		"Открой календарь":              {Screen: "calendar"},
		"открой, пожалуйста, календарь": {Screen: "calendar"},
		"Открой календарь, пожалуйста.": {Screen: "calendar"},
		"Покажи моё расписание":         {Screen: "calendar"},
		"Open my calendar":             {Screen: "calendar"},
		"Show me the calendar, please": {Screen: "calendar"},
		"Домой":                        {Screen: "home"},
		"Перейди на главный экран":       {Screen: "home"},
		"Вернись на главную":             {Screen: "home"},
		"На главную":                     {Screen: "home"},
		"Go home":                        {Screen: "home"},
		"Go back to the home screen":     {Screen: "home"},
		"Take me home":                   {Screen: "home"},
		"Покажи сообщения":               {Screen: "view", ID: "messages"},
		"Покажи мне мои сообщения":       {Screen: "view", ID: "messages"},
		"Show me my messages":            {Screen: "view", ID: "messages"},
		"Открой уведомления":             {Screen: "view", ID: "messages"},
		"Открой заметки":                 {Screen: "view", ID: "notes"},
		"Покажи напоминания":             {Screen: "view", ID: "reminders"},
		"Открой карту":                   {Screen: "view", ID: "maps"},
		"Открой музыку":                  {Screen: "view", ID: "media"},
		"Покажи погоду":                  {Screen: "view", ID: "weather"},
		"Открой агентов":                 {Screen: "agents"},
		"Открой экран агентов":           {Screen: "agents"},
		"Show the tasks":                 {Screen: "agents"},
		"Перейди в чат":                  {Screen: "chat"},
		"Открой разговор":                {Screen: "listen"},
		"Чат":                            {Screen: "chat"},
		"Открой":                         {},
		"Открой дверь":                   {},
		"Открой календарь на пятницу":    {},
		"Не открывай календарь":          {},
		"Какая погода завтра":            {},
		"Поехали домой":                  {},
		"Show me the way home from here": {},
	} {
		got, asked, known := place(text)
		if got != want || known != (want != proto.Link{}) {
			t.Errorf("%q: %+v, %v", text, got, known)
		}
		bare := text == "Чат" || text == "Домой"
		if known && asked == bare {
			t.Errorf("%q: asked is %v", text, asked)
		}
	}
}
