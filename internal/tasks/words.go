package tasks

import (
	"errors"
	"strconv"
	"strings"

	"github.com/veqri/veqri/internal/agent"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

// problem tells what to do about an agent that cannot work.
func (s *Service) problem(p agent.Provider, err error) string {
	if known, ok := errors.AsType[*proto.Error](err); ok {
		return known.Message
	}
	name, codex := p.Label(), p.ID() == proto.Codex
	if rules, ok := errors.AsType[*agent.RulesError](err); ok {
		return s.say(name+" не начнёт задачу, пока команды разрешены без вопроса. Уберите разрешения из "+rules.File,
			name+" starts no task while commands are allowed without a question. Remove what allows them from "+rules.File)
	}
	switch {
	case errors.Is(err, agent.ErrNotInstalled) && codex:
		return s.say(name+" не установлен. Поставьте на компьютер приложение ChatGPT или Codex CLI.",
			name+" is not installed. Install the ChatGPT app or Codex CLI on the computer.")
	case errors.Is(err, agent.ErrNotInstalled):
		return s.say(name+" не установлен. Поставьте на компьютер Claude Code.",
			name+" is not installed. Install Claude Code on the computer.")
	case errors.Is(err, agent.ErrNotSignedIn) && codex:
		return s.say(name+" не вошёл в аккаунт. Выполните на компьютере: codex login.",
			name+" is not signed in. Run this on the computer: codex login.")
	case errors.Is(err, agent.ErrNotSignedIn):
		return s.say(name+" не вошёл в аккаунт. Выполните на компьютере claude, затем /login.",
			name+" is not signed in. Run claude on the computer, then /login.")
	}
	return s.say(name+" не отвечает. Проверьте его на компьютере.", name+" does not answer. Look at it on the computer.")
}

// news is one line about a task that waits or has ended.
func (s *Service) news(task proto.Task) string {
	what := s.say(" закончил", " has finished")
	switch task.State {
	case proto.TaskWaiting:
		what = s.say(" спрашивает", " asks")
	case proto.TaskFailed:
		what = s.say(" остановился с ошибкой", " stopped with an error")
	case proto.TaskInterrupted:
		what = s.say(" не успел закончить", " was cut short")
	}
	return s.label(task.Agent) + what + " · " + task.Project
}

// activity puts a verb before a bare fact such as a command or a file name.
func (s *Service) activity(kind proto.LogKind, text string) string {
	verb := ""
	switch kind {
	case proto.LogCommand:
		verb = s.say("Выполняет ", "Runs ")
	case proto.LogEdit:
		verb = s.say("Меняет ", "Edits ")
	case proto.LogRead:
		verb = s.say("Читает ", "Reads ")
	case proto.LogSearch:
		verb = s.say("Ищет ", "Searches for ")
	case proto.LogPlan:
		verb = s.say("Планирует ", "Plans ")
	case proto.LogAgent:
		return s.say("Пишет ответ", "Writes the answer")
	default:
		if text == "" {
			return s.say("Думает", "Thinks")
		}
	}
	return shorten(strings.TrimSpace(verb+oneLine(text)), 120)
}

// localise writes the texts of a request, which an agent leaves out.
func localise(lang proto.Lang, name string, r *proto.AgentRequest) {
	switch r.Kind {
	case proto.RequestCommand:
		r.Title = core.Text(lang, "Выполнить команду", "Run a command")
	case proto.RequestEdit:
		r.Title = core.Text(lang, "Изменить файлы вне проекта", "Change files outside the project")
	case proto.RequestNetwork:
		r.Title = core.Text(lang, "Выйти в сеть", "Use the network")
	case proto.RequestQuestion:
		r.Title = core.Text(lang, name+" спрашивает", name+" asks")
	default:
		r.Title = core.Text(lang, name+" просит разрешения", name+" asks for permission")
	}
	for i := range r.Choices {
		c := &r.Choices[i]
		switch c.Key {
		case agent.ChoiceOnce:
			c.Label = core.Text(lang, "Разрешить один раз", "Allow once")
		case agent.ChoiceSession:
			c.Label = core.Text(lang, "Разрешать до конца задачи", "Allow until the task ends")
		case agent.ChoiceDeny:
			c.Label = core.Text(lang, "Запретить", "Do not allow")
			if r.Kind == proto.RequestQuestion {
				c.Label = core.Text(lang, "Не отвечать", "Do not answer")
			}
		case agent.ChoiceStop:
			c.Label = core.Text(lang, "Остановить", "Stop")
		case agent.ChoiceAnswer:
			c.Label = core.Text(lang, "Ответить", "Answer")
		}
	}
}

// glance counts tasks for the launcher: "1 ждёт вас", "2 работают".
func glance(lang proto.Lang, waiting, working int) string {
	// 1 and 21 are singular in Russian, 11 is not.
	single := func(n int) bool { return n == 1 || lang != proto.English && n%10 == 1 && n%100 != 11 }
	switch {
	case waiting > 0 && single(waiting):
		return strconv.Itoa(waiting) + core.Text(lang, " ждёт вас", " waits for you")
	case waiting > 0:
		return strconv.Itoa(waiting) + core.Text(lang, " ждут вас", " wait for you")
	case working > 0 && single(working):
		return strconv.Itoa(working) + core.Text(lang, " работает", " works")
	case working > 0:
		return strconv.Itoa(working) + core.Text(lang, " работают", " work")
	}
	return ""
}
