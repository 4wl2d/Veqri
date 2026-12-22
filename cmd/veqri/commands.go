package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/config"
	"github.com/veqri/veqri/internal/console"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
	"github.com/veqri/veqri/internal/speech/whisper"
)

func versionCommand(_ context.Context, e env, args []string) error {
	if err := none(e, "version", args); err != nil {
		return err
	}
	fmt.Fprintln(e.out, "veqri", core.Version)
	return nil
}

func statusCommand(ctx context.Context, e env, args []string) error {
	if err := none(e, "status", args); err != nil {
		return err
	}
	status, err := coreStatus(ctx, e)
	if err != nil {
		return err
	}
	e.say("VEQRI %s работает", "VEQRI %s is running", status.Version)
	e.say("Адрес для устройств: %s", "Address for devices: %s", status.Origin)
	waiting := 0
	for _, part := range status.Parts {
		if part.State != console.Works {
			waiting++
		}
	}
	if waiting > 0 {
		e.say("Готово %d из %d, подробности: veqri doctor", "%d of %d ready, details: veqri doctor", len(status.Parts)-waiting, len(status.Parts))
	}
	return nil
}

func coreStatus(ctx context.Context, e env) (console.Status, error) {
	var status console.Status
	return status, ask(ctx, e, "GET", "status", nil, &status)
}

func doctorCommand(ctx context.Context, e env, args []string) error {
	if err := none(e, "doctor", args); err != nil {
		return err
	}
	status, err := coreStatus(ctx, e)
	if errors.Is(err, errStopped) {
		status.Parts = append([]console.Part{{Title: e.text("Ядро", "Core"), State: console.Off,
			Text: e.text("Не запущено. Запустить: veqri install", "Not running. Start it: veqri install")}}, partsWithoutCore(ctx, e)...)
	} else if err != nil {
		return err
	}
	for _, part := range status.Parts {
		printPart(e, part)
	}
	return nil
}

var shapes = map[console.PartState]string{console.Works: "●", console.Starting: "◐", console.Wait: "◆", console.Off: "○"}

func printPart(e env, part console.Part) {
	fmt.Fprintf(e.out, "%s %-18s %s\n", shapes[part.State], part.Title, strings.TrimSpace(part.Text+" "+part.Link))
}

func consoleCommand(ctx context.Context, e env, args []string) error {
	if err := none(e, "console", args); err != nil {
		return err
	}
	var opened console.Opened
	if err := ask(ctx, e, "POST", "open", nil, &opened); err != nil {
		return err
	}
	if runtime.GOOS == "darwin" && browser(ctx, opened.URL).Run() == nil {
		return nil
	}
	e.say("Откройте в браузере, ссылка работает один раз и две минуты:", "Open this in a browser; the link works once, for two minutes:")
	fmt.Fprintln(e.out, opened.URL)
	return nil
}

// browser opens a link that lets the first one in who has it. Every user of the
// computer can read the arguments of a program, so the link is not among them.
func browser(ctx context.Context, link string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript")
	cmd.Stdin = strings.NewReader(`open location "` + link + `"`)
	return cmd
}

func pairCommand(ctx context.Context, e env, args []string) error {
	if err := none(e, "pair", args); err != nil {
		return err
	}
	var code console.Code
	if err := ask(ctx, e, "POST", "pair", nil, &code); err != nil {
		return err
	}
	e.say("Код:    %s %s", "Code:     %s %s", code.Code[:4], code.Code[4:])
	e.say("Адрес:  %s", "Address:  %s", code.Origin)
	e.say("Работает один раз, до %s.", "Works once, until %s.", code.Expires.Local().Format("15:04"))
	if strings.HasPrefix(code.Origin, "http://") {
		e.say("Частная сеть выключена, очки и телефон сюда не дойдут. Включить: veqri tailnet up",
			"The private network is off, so glasses and phone cannot reach this address. Turn it on: veqri tailnet up")
	}
	return nil
}

// widgetCommand prints the key alone, so that a build script can read it.
func widgetCommand(ctx context.Context, e env, args []string) error {
	flags := flag.NewFlagSet("widget", flag.ContinueOnError)
	renew := flags.Bool("new", false, e.text("новый ключ; прежний больше ничего не откроет", "a new key; the old one opens nothing any more"))
	if _, err := parse(e, flags, args, 0); err != nil {
		return err
	}
	method := "GET"
	if *renew {
		method = "POST"
	}
	var widget console.Widget
	if err := ask(ctx, e, method, "widget", nil, &widget); err != nil {
		return err
	}
	fmt.Fprintln(e.out, widget.Key)
	return nil
}

// choose splits the word after a command from its arguments.
func choose(e env, name string, args []string, words ...string) (string, []string, error) {
	if len(args) > 0 {
		for _, word := range words {
			if args[0] == word {
				return word, args[1:], nil
			}
		}
	}
	fmt.Fprintf(e.out, "veqri %s %s\n", name, strings.Join(words, "|"))
	return "", nil, errUsage
}

func tailnetCommand(ctx context.Context, e env, args []string) error {
	word, args, err := choose(e, "tailnet", args, "up", "down", "status")
	if err != nil {
		return err
	}
	if err := none(e, "tailnet "+word, args); err != nil {
		return err
	}
	if word != "status" {
		if err := ask(ctx, e, "POST", "network", console.NetworkSwitch{On: word == "up"}, nil); err != nil {
			return err
		}
	}
	said := ""
	for {
		status, err := coreStatus(ctx, e)
		if err != nil {
			return err
		}
		for _, part := range status.Parts {
			if part.ID != networkPart {
				continue
			}
			if text := strings.TrimSpace(part.Text + " " + part.Link); text != said {
				fmt.Fprintln(e.out, text)
				said = text
			}
			if word != "up" || part.State == console.Works {
				return nil
			}
		}
		if err := sleep(ctx, time.Second); err != nil {
			return err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

type list []string

func (l *list) String() string { return strings.Join(*l, ", ") }

func (l *list) Set(value string) error {
	*l = append(*l, value)
	return nil
}

func projectCommand(ctx context.Context, e env, args []string) error {
	word, args, err := choose(e, "project", args, "add", "list", "remove")
	if err != nil {
		return err
	}
	switch word {
	case "add":
		return addProject(ctx, e, args)
	case "remove":
		return removeProject(ctx, e, args)
	}
	if err := none(e, "project list", args); err != nil {
		return err
	}
	var known console.ProjectList
	if err := ask(ctx, e, "GET", "projects", nil, &known); err != nil {
		return err
	}
	if len(known.Projects) == 0 {
		e.say("Проектов нет. Добавить: veqri project add ПАПКА", "No projects. Add one: veqri project add FOLDER")
	}
	for _, project := range known.Projects {
		fmt.Fprintf(e.out, "%s\n  %s\n", strings.Join(append([]string{project.Name}, project.Aliases...), ", "), project.Dir+project.Problem)
	}
	return nil
}

func addProject(ctx context.Context, e env, args []string) error {
	flags := flag.NewFlagSet("project add [FOLDER]", flag.ContinueOnError)
	name := flags.String("name", "", e.text("имя вместо имени папки", "a name other than the folder's"))
	var aliases list
	flags.Var(&aliases, "alias", e.text("как ещё его называют; можно повторять", "what else it is called; may be repeated"))
	found, err := parse(e, flags, args, 1)
	if err != nil {
		return err
	}
	dir := "."
	if len(found) == 1 {
		dir = found[0]
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	var added proto.Project
	if err := ask(ctx, e, "POST", "projects", console.ProjectAdd{Dir: dir, Name: *name, Aliases: aliases}, &added); err != nil {
		return err
	}
	e.say("Агенты могут работать в проекте «%s».", "Agents may now work in “%s”.", added.Name)
	return nil
}

func removeProject(ctx context.Context, e env, args []string) error {
	found, err := parse(e, flag.NewFlagSet("project remove NAME", flag.ContinueOnError), args, 1)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		e.say("Какой проект? veqri project remove ИМЯ", "Which project? veqri project remove NAME")
		return errUsage
	}
	project, _, err := findProject(ctx, e, found[0])
	if err != nil {
		return err
	}
	if err := ask(ctx, e, "DELETE", "projects/"+project.ID, nil, nil); err != nil {
		return err
	}
	e.say("«%s» больше не проект. Папка осталась на месте.", "“%s” is no longer a project. The folder stays.", project.Name)
	return nil
}

// findProject finds a project by its name, alias or folder. Without a name it is
// the only one, or the one used last.
func findProject(ctx context.Context, e env, name string) (console.Project, []proto.AgentStatus, error) {
	var known console.ProjectList
	if err := ask(ctx, e, "GET", "projects", nil, &known); err != nil {
		return console.Project{}, nil, err
	}
	if name == "" && len(known.Projects) > 0 {
		return known.Projects[0], known.Agents, nil
	}
	dir, _ := filepath.Abs(name)
	for _, project := range known.Projects {
		if project.Dir == dir {
			return project, known.Agents, nil
		}
		for _, one := range append([]string{project.Name}, project.Aliases...) {
			if strings.EqualFold(one, name) {
				return project, known.Agents, nil
			}
		}
	}
	return console.Project{}, nil, proto.Fail(proto.NotFound, e.text(
		"такого проекта нет, смотрите veqri project list", "no such project, see veqri project list"))
}

func taskCommand(ctx context.Context, e env, args []string) error {
	flags := flag.NewFlagSet(`task "text"`, flag.ContinueOnError)
	agent := flags.String("agent", "", e.text("claude или codex", "claude or codex"))
	name := flags.String("project", "", e.text("имя проекта; без него последний", "the project; the last one without it"))
	words, err := parse(e, flags, args, 1<<10)
	if err != nil {
		return err
	}
	if len(words) == 0 {
		e.say(`Что сделать? veqri task "почини тест" --agent claude --project маяк`,
			`What should be done? veqri task "fix the test" --agent claude --project lighthouse`)
		return errUsage
	}
	project, agents, err := findProject(ctx, e, *name)
	if err != nil {
		return err
	}
	for _, one := range agents {
		if *agent == "" && one.Ready {
			*agent = string(one.ID)
		}
	}
	start := proto.TaskStart{Agent: proto.AgentID(*agent), ProjectID: project.ID, Text: strings.Join(words, " ")}
	var task proto.TaskID
	if err := ask(ctx, e, "POST", "tasks", start, &task); err != nil {
		return err
	}
	return follow(ctx, e, task.TaskID)
}

// follow prints what the agent does until it is done.
func follow(ctx context.Context, e env, id string) error {
	var seen int64 = -1
	asked := ""
	for {
		var task proto.TaskDetail
		if err := ask(ctx, e, "GET", "tasks/"+id, nil, &task); err != nil {
			if errors.Is(err, context.Canceled) {
				e.say("\nЗадача продолжается, она видна в консоли: veqri console", "\nThe task goes on, the console shows it: veqri console")
			}
			return err
		}
		for _, entry := range task.Log {
			if entry.Seq > seen {
				fmt.Fprintf(e.out, "%s  %-8s %s\n", entry.At.Local().Format("15:04:05"), entry.Kind, strings.ReplaceAll(entry.Text, "\n", "\n"+strings.Repeat(" ", 19)))
				seen = entry.Seq
			}
		}
		if task.Request != nil && task.Request.ID != asked {
			asked = task.Request.ID
			fmt.Fprintf(e.out, "◆ %s\n  %s\n", task.Request.Title, task.Request.Detail)
			e.say("  Ответьте на очках или в консоли: veqri console", "  Answer on the glasses or in the console: veqri console")
		}
		if !task.State.Active() {
			if task.State == proto.TaskDone {
				fmt.Fprintf(e.out, "\n%s\n", task.Result)
				return nil
			}
			if task.Error != "" {
				return errors.New(task.Error)
			}
			return errors.New(e.text("задача остановлена", "the task was stopped"))
		}
		if err := sleep(ctx, 500*time.Millisecond); err != nil {
			e.say("\nЗадача продолжается, она видна в консоли: veqri console", "\nThe task goes on, the console shows it: veqri console")
			return err
		}
	}
}

func modelCommand(ctx context.Context, e env, args []string) error {
	word, args, err := choose(e, "model", args, "install")
	if err != nil {
		return err
	}
	if err := none(e, "model "+word, args); err != nil {
		return err
	}
	model, err := whisper.Install(ctx, e.config.Models())
	if err != nil {
		return err
	}
	if model != e.config.Model {
		e.say("Модель загружена в %s, но в %s указана другая: %s", "The model is in %s, but %s names another one: %s",
			model, config.File(e.config.Home), e.config.Model)
		return nil
	}
	e.say("Модель речи готова.", "The speech model is ready.")
	return nil
}
