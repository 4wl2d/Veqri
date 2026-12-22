package proto

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

// example is one file in protocol/fixtures. The name begins with topic, event,
// request, answer, frame or http; a name that ends with ".min" shows the message
// with every optional field left out.
type example struct {
	name string
	// body is the Go value inside the frame; frame wraps its JSON.
	body  any
	frame func(body json.RawMessage) any
}

// audioExample lets a client check its encoder: frame is what the fields give.
type audioExample struct {
	Speaker byte   `json:"speaker"`
	Stream  uint16 `json:"stream"`
	Seq     uint32 `json:"seq"`
	PCM     string `json:"pcm"`
	Frame   string `json:"frame"`
}

// settingsPatch is the body of settings.set: any part of Settings.
type settingsPatch struct {
	Lang        *Lang   `json:"lang,omitempty"`
	Speech      *string `json:"speech,omitempty"`
	Countdown   *int    `json:"countdown,omitempty"`
	Brain       *string `json:"brain,omitempty"`
	TranslateTo *Lang   `json:"translateTo,omitempty"`
	Hints       *bool   `json:"hints,omitempty"`
}

type health struct {
	OK      bool   `json:"ok"`
	Version string `json:"version"`
}

type none struct{}

func uuid(n int) string { return fmt.Sprintf("6f1c2d3e-4b5a-4c6d-8e7f-%012d", n) }

func at(text string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		panic(err)
	}
	return t
}

func topic(file, name string, body any) example {
	return example{"topic." + file, body, func(raw json.RawMessage) any {
		return TopicPush{Topic: name, Rev: 7, Body: raw}
	}}
}

func event(file, name string, body any) example {
	return example{"event." + file, body, func(raw json.RawMessage) any {
		return EventPush{Event: name, Body: raw}
	}}
}

func request(file, op string, body any) example {
	return example{"request." + file, body, func(raw json.RawMessage) any {
		return Request{ID: uuid(1), Op: op, Body: raw}
	}}
}

func answer(file string, body any) example {
	return example{"answer." + file, body, func(raw json.RawMessage) any {
		return Response{Re: uuid(1), OK: true, Body: raw}
	}}
}

func plain(file string, body any) example {
	return example{file, body, func(raw json.RawMessage) any { return raw }}
}

// op is an operation whose request and answer have one form each.
func op(name string, body, result any) []example {
	return []example{request(name, name, body), answer(name, result)}
}

func examples() []example {
	var (
		taskID     = uuid(10)
		projectID  = uuid(20)
		eventID    = "google:7f3k2m"
		noteID     = uuid(30)
		requestID  = uuid(40)
		planID     = uuid(50)
		listenID   = uuid(60)
		followUpID = uuid(61)
		created    = at("2026-12-22T06:54:07.120Z")
		updated    = at("2026-12-22T07:02:41.905Z")
		ended      = at("2026-12-22T07:05:12.004Z")
		leave      = at("2026-12-22T14:25:00+03:00")
		battery    = 82
		volume     = 40
		next       = 16000
		yes        = true
		heading    = 271.5
		speed      = 1.4
	)

	review := Event{
		ID: eventID, Title: "Созвон по релизу «Маяка»",
		Start: at("2026-12-22T15:00:00+03:00"), End: at("2026-12-22T15:30:00+03:00"),
		Place: "Переговорная «Север», ул. Речная, 4", Join: "https://meet.example.com/mayak",
		Notes: "Взять список проверок.\nРешить про дату выпуска.", Calendar: "Работа",
		People: []string{"Лена Орлова", "Mark Hill"}, LeaveAt: &leave, CanEdit: true,
	}
	birthday := Event{
		ID: "google:9d1a0c", Title: "День рождения Тимура", AllDay: true,
		Start: at("2026-12-24T00:00:00+03:00"), End: at("2026-12-25T00:00:00+03:00"),
	}
	location := Location{Lat: 59.9386, Lon: 30.3141, Accuracy: 12.5, Heading: &heading, Speed: &speed, At: updated}
	bareLocation := Location{Lat: 59.9386, Lon: 30.3141, At: updated}

	running := Task{
		ID: taskID, Agent: Claude, ProjectID: projectID, Project: "Маяк",
		Title: "Почини падение при запуске без сети", State: TaskWaiting,
		Activity: "Ждёт ответа на вопрос", CreatedAt: created, UpdatedAt: updated,
	}
	queued := Task{
		ID: uuid(11), Agent: Codex, ProjectID: projectID, Project: "Маяк",
		Title: "Обнови снимки экранов", State: TaskQueued, CreatedAt: created, UpdatedAt: created,
	}
	done := Task{
		ID: uuid(12), Agent: Codex, ProjectID: uuid(21), Project: "orbit-site",
		Title: "Add a page about delivery", State: TaskDone, CreatedAt: created, UpdatedAt: ended, EndedAt: &ended,
	}
	failed := done
	failed.ID, failed.State = uuid(13), TaskFailed

	startPlan := Plan{
		ID: planID, Title: "Claude → Маяк", Text: "Почини падение при запуске без сети и добавь тест",
		Detail: "Новая задача", Confirm: "auto", Countdown: 3,
		Choices: []Choice{{ID: projectID, Label: "Маяк"}, {ID: uuid(21), Label: "orbit-site"}},
		Choice:  projectID, Risky: true,
	}
	tapPlan := Plan{ID: planID, Title: "Сообщение Лене", Text: "Опаздываю на десять минут", Confirm: "tap"}
	receipt := Receipt{Title: "Передано", Detail: "Claude · Маяк", Open: &Link{Screen: ScreenAgents, ID: taskID}}
	outcome := Outcome{Receipt: &receipt, Open: "notes/" + noteID, Plan: &tapPlan}
	bareOutcome := Outcome{Receipt: &Receipt{Title: "Готово"}}

	fullContext := VoiceContext{
		Screen: "agents", TaskID: taskID, RequestID: requestID, ProjectID: projectID, Agent: Claude,
		EventID: eventID, Path: "notes/" + noteID, Row: noteID,
	}
	home := VoiceContext{Screen: "home"}

	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAABAAAAAIBAMAAAACWGKkAAAAMFBMVEUAAAAREREiIiIzMzNERERVVVVmZmZ3d3eIiIiZmZmqqqq7u7vMzMzd3d3u7u7///97EBgKAAAAMUlEQVR42jTJIQHAMBAEwQHHY+kc1L+LB+Ut+SzcUS8VPEKJqaDODp3g21CZayf+AQDGPw7OiQ8S6QAAAABJRU5ErkJggg==")
	if err != nil {
		panic(err)
	}
	const sound = "010102010302010000003412ff7f0080ffff"
	frame, err := hex.DecodeString(sound)
	if err != nil {
		panic(err)
	}
	audio, err := DecodeAudio(frame)
	if err != nil {
		panic(err)
	}

	hello := Hello{
		Protocol: Version, Role: RoleGlasses, App: "veqri-glasses/2.0.0", Lang: Russian,
		TZ: "Europe/Moscow", Topics: []string{"settings", "modules", "now", "tasks"},
	}
	lang, speech, countdown, brain, translate, hints := English, "ru", 5, "claude", Russian, false

	list := []example{
		plain("frame.audio", audioExample{
			Speaker: audio.Speaker, Stream: audio.Stream, Seq: audio.Seq,
			PCM: hex.EncodeToString(audio.PCM), Frame: sound,
		}),
		plain("frame.request.min", Request{ID: uuid(1), Op: "chat.stop"}),
		plain("frame.answer.min", Response{Re: uuid(1), OK: true}),
		plain("frame.error", Response{Re: uuid(1), Error: Fail(BadRequest, "Ничего не расслышал")}),

		plain("http.health", health{OK: true, Version: "2.0.0"}),
		plain("http.pair.request", Pair{Code: "40718265", Name: "Очки", Role: RoleGlasses}),
		plain("http.pair.answer", Paired{
			DeviceID: uuid(70), Token: "example-token-not-a-secret", Origin: "https://veqri.example.ts.net",
		}),
		plain("http.error", struct {
			Error *Error `json:"error"`
		}{Fail(Denied, "Код не подошёл. Создайте новый: veqri pair")}),

		topic("settings", "settings", Settings{
			Lang: Russian, Speech: "auto", Countdown: 3, Brain: "auto", TranslateTo: Russian, Hints: true,
		}),
		topic("modules", "modules", Modules{Modules: []ModuleInfo{
			{ID: "agents", Title: "Агенты", Screen: ScreenAgents, Glance: "2 работают", Badge: 1},
			{ID: "calendar", Title: "Календарь", Screen: ScreenCalendar, Glance: "3 дела"},
			{ID: "chat", Title: "Чат", Screen: ScreenChat},
			{ID: "listen", Title: "Разговор", Screen: ScreenListen},
			{ID: "messages", Title: "Сообщения", Screen: ScreenView, Glance: "3", Badge: 3},
		}}),
		topic("modules.min", "modules", Modules{Modules: []ModuleInfo{}}),
		topic("now", "now", Now{
			Next:    &review,
			Weather: &Weather{Temp: -3.5, Text: "снег", Later: "к вечеру −8°", At: updated},
			Phone:   &PhoneStatus{Online: true, Battery: &battery, Charging: true},
			Attention: []Attention{
				{ID: requestID, Text: "Claude спрашивает · Маяк", Open: Link{Screen: ScreenAgents, ID: taskID}},
				{ID: "messages", Text: "3 новых сообщения", Open: Link{Screen: ScreenView, ID: "messages"}},
				{ID: "calendar", Text: "Нет доступа к календарю", Open: Link{Screen: ScreenCalendar}},
			},
		}),
		topic("now.phone-offline", "now", Now{
			Weather: &Weather{Temp: 4, Text: "ясно", At: updated}, Phone: &PhoneStatus{}, Attention: []Attention{},
		}),
		topic("now.min", "now", Now{Attention: []Attention{}}),
		topic("projects", "projects", Projects{
			Projects: []Project{
				{ID: projectID, Name: "Маяк", Aliases: []string{"маяк", "mayak"}, LastUsed: &updated},
				{ID: uuid(21), Name: "orbit-site", Aliases: []string{}},
			},
			Agents: []AgentStatus{
				{ID: Codex, Label: "Codex", Ready: true},
				{ID: Claude, Label: "Claude", Problem: "Войдите: выполните claude в терминале"},
			},
		}),
		topic("projects.min", "projects", Projects{Projects: []Project{}, Agents: []AgentStatus{}}),
		topic("tasks", "tasks", Tasks{Tasks: []Task{running, queued, done}}),
		topic("tasks.min", "tasks", Tasks{Tasks: []Task{}}),
		topic("task", "task:"+taskID, TaskDetail{
			Task: running,
			Log: []LogEntry{
				{Seq: 1, At: created, Kind: LogYou, Text: "Почини падение при запуске без сети и добавь тест"},
				{Seq: 2, At: created, Kind: LogPlan, Text: "Найти место падения, исправить, проверить"},
				{Seq: 3, At: created, Kind: LogSearch, Text: "connectOnStart"},
				{Seq: 4, At: created, Kind: LogRead, Text: "src/start.kt"},
				{Seq: 5, At: updated, Kind: LogEdit, Text: "src/start.kt +12 −3"},
				{Seq: 6, At: updated, Kind: LogCommand, Text: "make test"},
				{Seq: 7, At: updated, Kind: LogAgent, Text: "Тест проходит. Осталось отправить ветку."},
				{Seq: 8, At: updated, Kind: LogNote, Text: "Ждёт ответа"},
			},
			Request: &AgentRequest{
				ID: requestID, TaskID: taskID, Kind: RequestCommand, Title: "Выполнить команду вне песочницы",
				Detail: "git push origin fix/offline-start", Reason: "Нужна сеть, чтобы отправить ветку", Risky: true,
				Choices: []RequestChoice{
					{Key: "once", Label: "Разрешить один раз", Allows: true},
					{Key: "session", Label: "Разрешить до конца задачи", Allows: true},
					{Key: "deny", Label: "Запретить"},
				},
				CreatedAt: updated,
			},
			WaitingRequests: 2,
		}),
		topic("task.question", "task:"+taskID, TaskDetail{
			Task: running,
			Log:  []LogEntry{},
			Request: &AgentRequest{
				ID: uuid(41), TaskID: taskID, Kind: RequestQuestion, Title: "Claude спрашивает",
				Detail:  "Какой порядок загрузки оставить?",
				Choices: []RequestChoice{{Key: "answer", Label: "Ответить", Allows: true}, {Key: "deny", Label: "Не отвечать"}},
				Questions: []Question{
					{ID: "order", Text: "Какой порядок загрузки оставить?", Options: []QuestionOption{
						{Key: "cache", Label: "Сначала сохранённое"}, {Key: "network", Label: "Сначала сеть"},
					}, Free: true},
					{ID: "targets", Text: "Где проверить?", Options: []QuestionOption{
						{Key: "phone", Label: "Телефон"}, {Key: "tablet", Label: "Планшет"},
					}, Multi: true},
				},
				CreatedAt: updated,
			},
			WaitingRequests: 1,
		}),
		topic("task.done", "task:"+done.ID, TaskDetail{
			Task: done, Log: []LogEntry{{Seq: 9, At: ended, Kind: LogAgent, Text: "The page is ready."}},
			Result: "The delivery page is ready and linked from the menu.", ResultLength: 5210,
		}),
		topic("task.failed", "task:"+failed.ID, TaskDetail{
			Task: failed, Log: []LogEntry{}, Error: "Codex остановился. Продолжите задачу голосом.",
		}),
		topic("task.min", "task:"+queued.ID, TaskDetail{Task: queued, Log: []LogEntry{}}),
		topic("agenda", "agenda", Agenda{Events: []Event{review, birthday}, SyncedAt: &updated, Source: "google", Problem: "Google не отвечает, показываю сохранённое"}),
		topic("agenda.min", "agenda", Agenda{Events: []Event{}, Source: "none"}),
		topic("chat", "chat", Chat{ID: uuid(80), Busy: true, Brain: Claude, Messages: []ChatMessage{
			{ID: uuid(81), Role: "you", Text: "Во сколько сегодня закат?", State: "done", At: created},
			{ID: uuid(82), Role: "assistant", Text: "Солнце сядет в 15:5", State: "streaming", At: updated, Note: "ищу в интернете"},
		}}),
		topic("chat.min", "chat", Chat{ID: uuid(80), Messages: []ChatMessage{}, Brain: Codex}),
		topic("listen", "listen", Listen{
			Active: true, ID: listenID, StartedAt: &created, Translate: true,
			Captions: []Caption{
				{ID: "c1", Who: "other", Text: "Could you send the draft tomorrow?", Translation: "Сможете прислать черновик завтра?", Final: true},
				{ID: "c2", Who: "you", Text: "Да, пришлю утром.", Final: true},
				{ID: "c3", Who: "unknown", Text: "И ещё"},
			},
			Hint: &Hint{ID: "h1", Kind: "reply", Text: "Уточните, к какому часу нужен черновик"},
		}),
		topic("listen.summary", "listen", Listen{
			ID: listenID, StartedAt: &created, Captions: []Caption{},
			Summary: &Summary{
				Text: "Обсудили черновик договора.", Agreements: []string{"Черновик будет завтра утром"},
				FollowUps: []FollowUp{
					{ID: followUpID, Text: "Прислать черновик Марку", Kind: "reminder"},
					{ID: uuid(62), Text: "Созвон в пятницу в 15:00", Kind: "event", Done: true},
				},
			},
		}),
		topic("listen.busy", "listen", Listen{ID: listenID, StartedAt: &created, Captions: []Caption{}, Busy: "готовлю итог"}),
		topic("listen.min", "listen", Listen{Captions: []Caption{}}),
		topic("view", "view:maps/route", View{
			Path: "maps/route", Title: "Маршрут", Status: "12 мин", Body: "Через 200 м поверните направо на Речную.",
			Rows: []Row{
				{ID: "step-1", Lead: "200 м", Title: "Направо на Речную", Meta: "сейчас", Open: "maps/route/step-1",
					Actions: []Action{{ID: "skip", Label: "Пропустить"}}},
				{ID: "step-2", Title: "Вы на месте"},
			},
			Actions: []Action{{ID: "stop", Label: "Закончить маршрут", Confirm: true}, {ID: "walk", Label: "Пешком"}},
			Talk:    "скажите, куда идти", Image: &Image{Width: 16, Height: 8, PNG: png},
			Needs: []string{"location"}, Empty: "Маршрута нет",
		}),
		topic("view.min", "view:notes", View{Path: "notes", Title: "Заметки"}),

		event("speech.partial", "speech.partial", SpeechPartial{Stream: 4, Text: "Клод, почини падение при"}),
		event("plan", "plan", PlanOffer{Plan: startPlan}),
		event("plan.min", "plan", PlanOffer{Plan: tapPlan}),
		event("open", "open", Link{Screen: ScreenAgents, ID: uuid(10)}),

		request("speech.open", "speech.open", SpeechOpen{Stream: 4, Purpose: "command", Context: fullContext}),
		request("speech.open.min", "speech.open", SpeechOpen{Stream: 5, Purpose: "listen", Context: home}),
		answer("speech.open", none{}),
		request("speech.close", "speech.close", SpeechClose{Stream: 4, Frames: 37, Cancel: true}),
		request("speech.close.min", "speech.close", SpeechClose{Stream: 4, Frames: 37}),
		answer("speech.close", VoiceResult{Text: "Клод, почини падение при запуске без сети и добавь тест", Plan: &startPlan}),
		answer("speech.close.note", VoiceResult{
			Text: "Купить фильтр для воды", Open: &Link{Screen: ScreenView, ID: "notes/" + noteID},
			Receipt: &Receipt{Title: "Заметка сохранена"},
		}),
		answer("speech.close.min", VoiceResult{Text: ""}),
		request("voice.text", "voice.text", VoiceText{Text: "что завтра?", Purpose: "command", Context: fullContext}),
		request("voice.text.min", "voice.text", VoiceText{Text: "что завтра?", Purpose: "chat", Context: home}),
		answer("voice.text", VoiceResult{Text: "что завтра?", Open: &Link{Screen: ScreenChat}}),

		request("plan.run", "plan.run", PlanRun{ID: planID, Choice: uuid(21)}),
		request("plan.run.min", "plan.run", PlanRun{ID: planID}),
		answer("plan.run", outcome),
		answer("plan.run.min", Outcome{}),

		request("settings.set", "settings.set", settingsPatch{
			Lang: &lang, Speech: &speech, Countdown: &countdown, Brain: &brain, TranslateTo: &translate, Hints: &hints,
		}),
		request("settings.set.min", "settings.set", settingsPatch{Hints: &hints}),
		request("settings.set.language", "settings.set", settingsPatch{Lang: &lang, Speech: &speech, TranslateTo: &translate}),
		answer("settings.set", Settings{Lang: lang, Speech: speech, Countdown: countdown, Brain: brain, TranslateTo: translate, Hints: hints}),

		request("tasks.answer", "tasks.answer", TaskAnswer{RequestID: uuid(41), Choice: "answer", Answers: []QuestionAnswer{
			{ID: "order", Text: "Сначала сохранённое, потом сеть"},
			{ID: "targets", Options: []string{"phone", "tablet"}},
		}}),
		request("tasks.answer.min", "tasks.answer", TaskAnswer{RequestID: requestID, Choice: "once"}),
		answer("tasks.answer", none{}),
		request("tasks.result", "tasks.result", TaskResultPage{TaskID: taskID, Offset: 0}),
		answer("tasks.result", TextPage{Text: "The delivery page is ready", Next: &next}),
		answer("tasks.result.min", TextPage{Text: " and linked from the menu."}),

		request("listen.start", "listen.start", ListenStart{Translate: &yes}),
		request("listen.start.min", "listen.start", ListenStart{}),
		answer("listen.start", ItemID{ID: listenID}),

		request("view.act", "view.act", ViewAct{Path: "notes", Action: "delete", Row: noteID}),
		request("view.act.min", "view.act", ViewAct{Path: "maps/route", Action: "stop"}),
		answer("view.act", bareOutcome),
		request("view.signal", "view.signal", ViewSignal{Path: "maps/route", Location: location}),
		request("view.signal.min", "view.signal", ViewSignal{Path: "maps/route", Location: bareLocation}),
		answer("view.signal", none{}),

		request("phone.state", "phone.state", PhoneState{
			Battery: &battery, Charging: true, Volume: &volume,
			Media:       &Media{App: "Музыка", Title: "Северный ветер", Artist: "Группа «Причал»", Playing: true},
			Permissions: map[string]bool{"calendar": true, "location": false, "notifications": true},
		}),
		request("phone.state.radio", "phone.state", PhoneState{Media: &Media{App: "Радио", Title: "Утренний эфир"}}),
		request("phone.state.min", "phone.state", PhoneState{}),
		answer("phone.state", none{}),
		request("phone.notifications", "phone.notifications", PhoneNotifications{Items: []PhoneNotification{
			{Key: "0|com.example.chat|17", App: "Письма", Package: "com.example.chat", Title: "Лена", Text: "Начнём на десять минут позже?", At: updated, CanReply: true, Person: "Лена Орлова"},
			{Key: "0|com.example.bank|3", App: "Банк", Package: "com.example.bank", Title: "Оплата", Text: "Покупка 320 ₽", At: created},
		}}),
		request("phone.notifications.min", "phone.notifications", PhoneNotifications{Items: []PhoneNotification{}}),
		answer("phone.notifications", none{}),
	}

	for _, pair := range [][]example{
		op("hello", hello, Welcome{Server: "veqri/2.0.0", Instance: uuid(90), Now: at("2026-12-22T07:02:41.905Z"), Protocol: Version}),
		op("topics.watch", Watch{Topics: []string{"settings", "task:" + taskID, "view:notes"}}, none{}),
		op("plan.drop", PlanID{ID: planID}, none{}),
		op("tasks.start", TaskStart{Agent: Claude, ProjectID: projectID, Text: "Почини падение при запуске без сети"}, TaskID{TaskID: taskID}),
		op("tasks.follow", TaskFollow{TaskID: taskID, Text: "И добавь тест"}, TaskID{TaskID: taskID}),
		op("tasks.cancel", TaskID{TaskID: taskID}, none{}),
		op("tasks.dismiss", TaskID{TaskID: taskID}, none{}),
		op("chat.send", ChatSend{Text: "Во сколько сегодня закат?"}, MessageID{MessageID: uuid(81)}),
		op("chat.stop", none{}, none{}),
		op("chat.new", none{}, none{}),
		op("listen.ask", none{}, none{}),
		op("listen.stop", none{}, none{}),
		op("listen.close", none{}, none{}),
		op("listen.follow", ItemID{ID: followUpID}, Outcome{Receipt: &Receipt{Title: "Напомню завтра в 9:00"}}),
		op("agenda.refresh", none{}, none{}),
		op("agenda.act", AgendaAct{EventID: eventID, Action: "late"}, Outcome{Plan: &tapPlan}),
		op("phone.calendar", PhoneCalendar{From: "2026-12-22", To: "2027-01-12", Events: []Event{review, birthday}}, none{}),
		op("phone.location", bareLocation, none{}),

		// The core asks these of the phone companion.
		op("phone.reply", PhoneReply{Key: "0|com.example.chat|17", Text: "Хорошо, до встречи"}, none{}),
		op("phone.dismiss", PhoneKey{Key: "0|com.example.chat|17"}, none{}),
		op("phone.media", PhoneMedia{Action: "next"}, none{}),
		op("phone.volume", PhoneVolume{Delta: -1}, none{}),
		op("phone.ring", PhoneRing{On: true}, none{}),
		op("phone.track", PhoneTrack{On: true, Every: 5}, none{}),
		op("phone.event.create", PhoneEvent{Event: review}, ItemID{ID: "phone:418"}),
		op("phone.event.update", PhoneEvent{Event: review}, none{}),
		op("phone.event.delete", ItemID{ID: "phone:418"}, none{}),
	} {
		list = append(list, pair...)
	}
	return list
}
