package voice

import (
	"fmt"
	"strings"
	"testing"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/proto"
)

var (
	atHome     = proto.VoiceContext{Screen: "home"}
	inAgents   = proto.VoiceContext{Screen: "agents"}
	inWeather  = proto.VoiceContext{Screen: "agents", ProjectID: "weather"}
	inGarden   = proto.VoiceContext{Screen: "agents", ProjectID: "garden"}
	withCodex  = proto.VoiceContext{Screen: "agents", ProjectID: "garden", Agent: proto.Codex}
	onTask     = proto.VoiceContext{Screen: "agents", TaskID: "t1", ProjectID: "weather", Agent: proto.Codex}
	ofClaude   = proto.VoiceContext{Screen: "agents", TaskID: "t2"}
	onRequest  = proto.VoiceContext{Screen: "agents", TaskID: "t1", RequestID: "r1"}
	inCalendar = proto.VoiceContext{Screen: "calendar", EventID: "e1"}
	inNotes    = proto.VoiceContext{Screen: "view", Path: "notes"}
	inMaps     = proto.VoiceContext{Screen: "view", Path: "maps/place"}
	inForecast = proto.VoiceContext{Screen: "view", Path: "weather"}
)

// happened describes the result in a few words.
func (w *world) happened(result proto.VoiceResult, err error) string {
	var all []string
	if events := w.take(); events != "" {
		all = append(all, events)
	}
	if err != nil {
		all = append(all, "error "+string(code(err)))
	}
	if p := result.Plan; p != nil {
		all = append(all, fmt.Sprintf("%s [%s] %s", p.Title, p.Confirm, p.Text))
	}
	if o := result.Open; o != nil {
		all = append(all, strings.TrimSpace(fmt.Sprintf("open %s %s", o.Screen, o.ID)))
	}
	if r := result.Receipt; r != nil {
		all = append(all, r.Title)
	}
	return strings.Join(all, "; ")
}

func TestRoute(t *testing.T) {
	asked := func(text string) string { return fmt.Sprintf("ask %q from r; open chat", text) }
	for _, c := range []struct {
		where proto.VoiceContext
		text  string
		want  string
	}{
		// An agent's name starts a task.
		{atHome, "Клод, почини падение в проекте погода", "claude → weather [auto] Почини падение"},
		{atHome, "Claude, fix the crash in weather", "claude → weather [auto] fix the crash"},
		{atHome, "Кодекс, в проекте погода обнови зависимости", "codex → weather [auto] Обнови зависимости"},
		{atHome, "кодыкс почини тесты", "codex → garden [auto] Почини тесты"},
		{inWeather, "Клоуд, почини тесты", "claude → weather [auto] Почини тесты"},
		{onTask, "Клод, проверь это", "claude → weather [auto] Проверь это"},
		{inNotes, "Клод, открой календарь", "claude → garden [auto] Открой календарь"},
		{atHome, "Клод, почини кассу в лавке", "claude → shop [tap] Почини кассу в лавке"},
		{atHome, "Клод, почини тесты в проекте абракадабра", "claude → garden [tap] Почини тесты в проекте абракадабра"},
		{atHome, "Codex, clean up the repo", "codex → garden [tap] clean up the repo"},
		// The open project stays unless another one is named as a project.
		{inGarden, "Клод, исправь заголовок на странице погоды", "claude → garden [tap] Исправь заголовок на странице погоды"},
		{inGarden, "Claude, move the weather page to the top", "claude → garden [tap] move the weather page to the top"},
		{inGarden, "Claude, fix the shop page", "claude → garden [tap] fix the shop page"},
		{inGarden, "Клод, почини падение в погоде", "claude → weather [auto] Почини падение"},
		{inGarden, "Клод, в погоде почини падение", "claude → weather [auto] Почини падение"},
		{inGarden, "Клод, почини в проекте погода падение", "claude → weather [auto] Почини падение"},
		{inGarden, "Claude, in weather fix the crash", "claude → weather [auto] fix the crash"},
		{inGarden, "Claude, in the weather project fix the crash", "claude → weather [auto] fix the crash"},
		{inWeather, "Клод, исправь заголовок на странице погоды", "claude → weather [auto] Исправь заголовок на странице погоды"},
		{inWeather, "Клод, почини падение в погоде", "claude → weather [auto] Почини падение"},
		{onTask, "Claude, fix the shop page", "claude → weather [tap] fix the shop page"},

		{atHome, "Клод", "error bad_request"},
		{atHome, "Клод, в проекте погода", "error bad_request"},
		{atHome, "Клод закончил?", "open agents"},
		{atHome, "Codex, are you done?", "open agents"},
		{atHome, "Клод, как там дела?", "open agents"},
		{onTask, "Кодекс, что ты сейчас делаешь?", "open agents"},

		// A task continues, whatever the words are.
		{onTask, "Добавь ещё тест на повтор", "follow t1 [auto] Добавь ещё тест на повтор"},
		{onTask, "Открой календарь", "follow t1 [auto] Открой календарь"},
		{onTask, "разреши один раз", "follow t1 [auto] разреши один раз"},
		{onTask, "Стоп", "follow t1 [auto] Стоп"},
		// So it does when its own agent is named.
		{onTask, "Кодекс, теперь добавь тест на повтор", "follow t1 [auto] Теперь добавь тест на повтор"},
		{onTask, "Codex, go on", "follow t1 [auto] go on"},
		{onTask, "Кодекс", "error bad_request"},
		{ofClaude, "Клод, продолжай", "follow t2 [auto] Продолжай"},
		{ofClaude, "Codex, check this", "codex → garden [auto] check this"},

		// A chosen project needs no name.
		{inWeather, "Обнови зависимости", "usual → weather [auto] Обнови зависимости"},
		{withCodex, "Обнови зависимости", "codex → garden [auto] Обнови зависимости"},
		{inAgents, "Что они делают?", asked("Что они делают?")},

		// Navigation.
		{atHome, "Открой календарь.", "open calendar"},
		{inCalendar, "Домой", "open home"},
		{inNotes, "Домой!", "open home"},
		{inNotes, "Покажи сообщения", "open view messages"},
		{atHome, "Покажи сообщения от Лены", asked("Покажи сообщения от Лены")},
		{atHome, "Погода", "open view weather"},

		// A view takes dictation, also of a word that names a screen.
		{inNotes, "Купить лампочки", "saved in notes"},
		{inNotes, "Музыка", "saved in notes"},
		{inMaps, "Домой", "saved in maps/place"},
		{inMaps, "На главный экран", "open home"},
		{inForecast, "Музыка", "open view media"},
		{inForecast, "Какие новости?", asked("Какие новости?")},
		{inCalendar, "Перенеси на час", asked("Перенеси на час")},

		// Everything else is for the assistant.
		{atHome, "Что у меня завтра?", asked("Что у меня завтра?")},
		{atHome, "Почини тесты, Клод", asked("Почини тесты, Клод")},
		{atHome, "Скажи Лене, что я опоздаю", asked("Скажи Лене, что я опоздаю")},
	} {
		w := newWorld(t)
		result, err := w.call(t.Context(), "r", "voice.text", proto.VoiceText{Text: c.text, Purpose: "command", Context: c.where})
		if got := w.happened(result, err); got != c.want {
			t.Errorf("%s, %q:\n got %s\nwant %s", c.where.Screen, c.text, got, c.want)
		}
		if err == nil && result.Text != c.text {
			t.Errorf("%q: the text became %q", c.text, result.Text)
		}
	}
}

func TestAgentIsToldToStop(t *testing.T) {
	const agents = "open agents"
	stop := func(project, title string) string { return "Остановить → " + project + " [tap] " + title }
	for _, c := range []struct {
		codex, claude proto.TaskState
		where         proto.VoiceContext
		text, want    string
	}{
		{proto.TaskDone, proto.TaskRunning, atHome, "Клод, стоп!", stop("garden-site", "Полив")},
		{proto.TaskDone, proto.TaskWaiting, ofClaude, "Клод, хватит.", stop("garden-site", "Полив")},
		{proto.TaskRunning, proto.TaskRunning, onTask, "Клод, отмени задачу", stop("garden-site", "Полив")},
		{proto.TaskRunning, proto.TaskQueued, onRequest, "Codex, cancel.", stop("Погода", "Прогноз")},
		{proto.TaskRunning, proto.TaskDone, atHome, "Codex, stop it", stop("Погода", "Прогноз")},
		{proto.TaskRunning, proto.TaskDone, atHome, "Claude, stop.", agents}, // it does nothing
		{proto.TaskDone, proto.TaskQueued, atHome, "Клод, остановись", agents},
		{proto.TaskDone, proto.TaskRunning, inGarden, "Клод, останови сборку при ошибке", "claude → garden [auto] Останови сборку при ошибке"},
	} {
		w := newWorld(t)
		w.request = permission(false, agent.ChoiceOnce, agent.ChoiceDeny)
		w.tasks[0].State, w.tasks[0].Title = c.codex, "Прогноз"
		w.tasks[1].State, w.tasks[1].Title = c.claude, "Полив"
		result, err := w.call(t.Context(), "r", "voice.text", proto.VoiceText{Text: c.text, Purpose: "command", Context: c.where})
		if got := w.happened(result, err); got != c.want {
			t.Errorf("%q:\n got %s\nwant %s", c.text, got, c.want)
		}
	}

	w := newWorld(t)
	w.tasks[1].State = proto.TaskRunning
	if _, err := w.call(t.Context(), "r", "voice.text", proto.VoiceText{Text: "Клод, стоп", Purpose: "command", Context: atHome}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := w.drafts[0].Run(t.Context(), ""); err != nil || outcome.Receipt.Open.ID != "t2" || w.take() != "cancel t2" {
		t.Errorf("the plan did something else: %+v, %v", outcome, err)
	}

	w = newWorld(t)
	w.tasks[1].State = proto.TaskRunning
	w.tasks = append(w.tasks, proto.Task{ID: "t3", Agent: proto.Claude, State: proto.TaskWaiting})
	result, err := w.call(t.Context(), "r", "voice.text", proto.VoiceText{Text: "Клод, стоп", Purpose: "command", Context: atHome})
	if got := w.happened(result, err); got != agents {
		t.Errorf("one of two: %s", got)
	}
}

func TestChatAlwaysAsks(t *testing.T) {
	for _, text := range []string{"Клод, почини тесты", "Домой", "разреши", "Добавь тест"} {
		w := newWorld(t)
		w.request = &proto.AgentRequest{ID: "r1"}
		result, err := w.call(t.Context(), "r", "voice.text", proto.VoiceText{Text: text, Purpose: "chat", Context: onRequest})
		if got, want := w.happened(result, err), fmt.Sprintf("ask %q from r; open chat", text); got != want {
			t.Errorf("got %s", got)
		}
	}
}

func TestUnclearProjectOffersChoices(t *testing.T) {
	w := newWorld(t)
	result, err := w.call(t.Context(), "r", "voice.text", proto.VoiceText{Text: "Клод, почини лавку", Purpose: "command", Context: atHome})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(result.Plan.Choices); got != "[{shop Лавка} {garden garden-site} {weather Погода}]" || result.Plan.Choice != "shop" {
		t.Errorf("choices %s, chosen %s", got, result.Plan.Choice)
	}
	result, err = w.call(t.Context(), "r", "voice.text", proto.VoiceText{Text: "Клод, почини лавку", Purpose: "command", Context: inWeather})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(result.Plan.Choices); got != "[{weather Погода} {shop Лавка} {garden garden-site}]" || result.Plan.Choice != "weather" {
		t.Errorf("with an open project: choices %s, chosen %s", got, result.Plan.Choice)
	}

	w.projects = nil
	if _, err := w.call(t.Context(), "r", "voice.text", proto.VoiceText{Text: "Клод, почини тесты", Purpose: "command", Context: atHome}); code(err) != proto.NotFound {
		t.Errorf("without projects: %v", err)
	}
}

func permission(risky bool, keys ...string) *proto.AgentRequest {
	r := &proto.AgentRequest{ID: "r1", TaskID: "t1", Kind: proto.RequestCommand, Detail: "git push", Risky: risky}
	labels := map[string]string{agent.ChoiceOnce: "Разрешить один раз", agent.ChoiceSession: "Разрешать до конца задачи",
		agent.ChoiceDeny: "Запретить", agent.ChoiceStop: "Остановить"}
	for _, key := range keys {
		r.Choices = append(r.Choices, proto.RequestChoice{Key: key, Label: labels[key], Allows: key == agent.ChoiceOnce || key == agent.ChoiceSession})
	}
	return r
}

func TestAnswersToPermission(t *testing.T) {
	all := []string{agent.ChoiceOnce, agent.ChoiceSession, agent.ChoiceDeny, agent.ChoiceStop}
	once, session := "answer r1 once []; Разрешено", "answer r1 session []; Разрешено"
	deny, stop := "answer r1 deny []; Запрещено", "answer r1 stop []; Запрещено"
	unclear := "error bad_request"
	for _, c := range []struct{ text, want string }{
		{"Разреши один раз.", once}, {"разрешить 1 раз", once}, {"Разрешаю", once}, {"Да, разреши!", once}, {"Да.", once},
		{"Можно", once}, {"Allow once.", once}, {"Yes, allow it.", once}, {"Approve", once},
		{"Разрешать до конца задачи", session}, {"Разреши на всю сессию", session}, {"Allow for this session", session},
		{"Нет, запрети.", deny}, {"Запрети", deny}, {"Нет.", deny}, {"Не разрешай", deny}, {"Нельзя!", deny},
		{"No, deny it.", deny}, {"Don't allow.", deny}, {"Don’t allow it", deny},
		{"Стоп", stop}, {"Остановись.", stop},
		{"Да, конечно.", once}, {"Yes, please.", once},
		{"Отмена.", deny}, {"Отмени.", deny}, {"Не нужно.", deny}, {"Отказать.", deny}, {"Отклоняю", deny}, {"Не делай!", deny},
		{"Cancel.", deny}, {"Cancel it", deny}, {"Nope.", deny},
		{"Кодекс, да.", once}, {"Codex, allow once", once}, {"Кодекс, запрети", deny},
		// Almost an answer is no answer.
		{"Не разреши один раз", unclear}, {"Разреши один раз и больше не спрашивай", unclear}, {"Разреши всё", unclear},
		{"Да, разреши, но только чтение", unclear}, {"Why allow that?", unclear}, {"Запрети ему это делать всегда", unclear},
		// Other words steer the agent, and the question stays.
		{"Лучше сделай через ветку", "follow t1 [auto] Лучше сделай через ветку"},
		{"Да нет", "follow t1 [auto] Да нет"},
		{"Хорошо.", "follow t1 [auto] Хорошо."},
		{"Кодекс, лучше сделай через ветку", "follow t1 [auto] Лучше сделай через ветку"},
		{"Клод, проверь это в проекте погода", "claude → weather [auto] Проверь это"},
	} {
		w := newWorld(t)
		w.request = permission(false, all...)
		result, err := w.call(t.Context(), "r", "voice.text", proto.VoiceText{Text: c.text, Purpose: "command", Context: onRequest})
		if got := w.happened(result, err); got != c.want {
			t.Errorf("%q:\n got %s\nwant %s", c.text, got, c.want)
		}
	}
}

func TestPermissionLimits(t *testing.T) {
	for _, c := range []struct {
		name, text string
		request    *proto.AgentRequest
		want       string
	}{
		{"risky", "Разреши один раз", permission(true, agent.ChoiceOnce, agent.ChoiceDeny), "error denied"},
		{"risky", "Разрешить один раз", permission(true, agent.ChoiceOnce, agent.ChoiceDeny), "error denied"},
		{"risky", "Нет, запрети", permission(true, agent.ChoiceOnce, agent.ChoiceDeny), "answer r1 deny []; Запрещено"},
		{"not offered", "Разреши на всю сессию", permission(false, agent.ChoiceOnce, agent.ChoiceDeny), "error bad_request"},
		{"only until the end", "Разреши", permission(false, agent.ChoiceSession, agent.ChoiceDeny), "answer r1 session []; Разрешено"},
		{"only until the end", "Да", permission(false, agent.ChoiceSession, agent.ChoiceDeny), "answer r1 session []; Разрешено"},
		{"once is not offered", "Разреши один раз", permission(false, agent.ChoiceSession, agent.ChoiceDeny), "error bad_request"},
		{"stop is not offered", "Стоп", permission(false, agent.ChoiceOnce, agent.ChoiceDeny), "answer r1 deny []; Запрещено"},
		{"already answered", "Разреши один раз", nil, "error expired"},
		{"already answered", "И добавь тест", nil, "follow t1 [auto] И добавь тест"},
	} {
		w := newWorld(t)
		w.request = c.request
		result, err := w.call(t.Context(), "r", "voice.text", proto.VoiceText{Text: c.text, Purpose: "command", Context: onRequest})
		if got := w.happened(result, err); got != c.want {
			t.Errorf("%s, %q: got %s, want %s", c.name, c.text, got, c.want)
		}
		if c.name == "once is not offered" && !strings.Contains(err.Error(), "Разрешать до конца задачи, Запретить") {
			t.Errorf("the refusal does not name the answers: %v", err)
		}
	}
	// Another question took the place of the one the wearer saw.
	w := newWorld(t)
	w.request = permission(false, agent.ChoiceOnce, agent.ChoiceDeny)
	w.request.ID = "r2"
	result, err := w.call(t.Context(), "r", "voice.text", proto.VoiceText{Text: "Разреши один раз", Purpose: "command", Context: onRequest})
	if got := w.happened(result, err); got != "error expired" {
		t.Errorf("another question: %s", got)
	}
}

func TestAnswersToQuestion(t *testing.T) {
	database := proto.Question{ID: "q1", Text: "Какую базу взять?", Options: []proto.QuestionOption{
		{Key: "a", Label: "SQLite (рекомендуется)"}, {Key: "b", Label: "Постгрес"},
	}}
	free := database
	free.Free = true
	for _, c := range []struct {
		question proto.Question
		text     string
		plan     string
		answer   string
	}{
		{database, "SQLite.", "Ответ → Погода [auto] SQLite (рекомендуется)", "answer r1 answer [{q1 [a] }]"},
		{database, "Второй вариант", "Ответ → Погода [auto] Постгрес", "answer r1 answer [{q1 [b] }]"},
		{database, "option one", "Ответ → Погода [auto] SQLite (рекомендуется)", "answer r1 answer [{q1 [a] }]"},
		{database, "Третий", "error bad_request", ""},
		{database, "Возьми что-нибудь простое", "error bad_request", ""},
		{free, "Возьми что-нибудь простое", "Ответ → Погода [auto] Возьми что-нибудь простое", "answer r1 answer [{q1 [] Возьми что-нибудь простое}]"},
		{free, "Нет", "Ответ → Погода [auto] Нет", "answer r1 answer [{q1 [] Нет}]"},
		{free, "Клод, реши сам", "Ответ → Погода [auto] Клод, реши сам", "answer r1 answer [{q1 [] Клод, реши сам}]"},
	} {
		w := newWorld(t)
		w.request = &proto.AgentRequest{ID: "r1", TaskID: "t1", Kind: proto.RequestQuestion, Questions: []proto.Question{c.question}}
		result, err := w.call(t.Context(), "r", "voice.text", proto.VoiceText{Text: c.text, Purpose: "command", Context: onRequest})
		if got := w.happened(result, err); got != c.plan {
			t.Errorf("%q: got %s, want %s", c.text, got, c.plan)
		}
		if c.answer == "" {
			continue
		}
		if outcome, err := w.drafts[0].Run(t.Context(), ""); err != nil || outcome.Receipt == nil || w.take() != c.answer {
			t.Errorf("%q: the plan did something else: %+v, %v", c.text, outcome, err)
		}
	}
	w := newWorld(t)
	w.request = &proto.AgentRequest{ID: "r1", Questions: []proto.Question{database, free}}
	result, err := w.call(t.Context(), "r", "voice.text", proto.VoiceText{Text: "второй", Purpose: "command", Context: onRequest})
	if err != nil || result != (proto.VoiceResult{Text: "второй"}) {
		t.Errorf("one of several questions: %+v, %v", result, err)
	}
}

func TestTypedTextIsChecked(t *testing.T) {
	for _, c := range []proto.VoiceText{
		{Text: "", Purpose: "command"}, {Text: " ... ", Purpose: "command"}, {Text: "Домой", Purpose: "listen"}, {Text: "Домой"},
		{Text: strings.Repeat("да ", 4000), Purpose: "command"},
	} {
		w := newWorld(t)
		result, err := w.call(t.Context(), "r", "voice.text", c)
		if got := w.happened(result, err); got != "error bad_request" {
			t.Errorf("%q for %q: %s", c.Text[:min(len(c.Text), 20)], c.Purpose, got)
		}
	}
}
