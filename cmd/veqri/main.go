// Command veqri is the core of VEQRI and the tool to set it up.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/veqri/veqri/internal/config"
	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

// env is what a command works with.
type env struct {
	config config.Config
	lang   proto.Lang
	out    io.Writer
}

func (e env) text(ru, en string) string { return core.Text(e.lang, ru, en) }

func (e env) say(ru, en string, args ...any) { fmt.Fprintf(e.out, e.text(ru, en)+"\n", args...) }

type command struct {
	name, args, ru, en string
	run                func(ctx context.Context, e env, args []string) error
}

func commands() []command {
	return []command{
		{"serve", "", "запустить ядро в этом окне", "run the core in this window", serveCommand},
		{"install", "", "запускать ядро при входе в систему", "start the core at login", installCommand},
		{"uninstall", "", "убрать автозапуск, данные останутся", "stop that; the data stays", uninstallCommand},
		{"status", "", "работает ли ядро и по какому адресу", "whether the core runs, and where", statusCommand},
		{"doctor", "", "что готово и чего не хватает", "what is ready and what is missing", doctorCommand},
		{"console", "", "открыть консоль в браузере", "open the console in the browser", consoleCommand},
		{"tailnet", "up|down|status", "частная сеть для очков и телефона", "the private network for glasses and phone", tailnetCommand},
		{"pair", "", "код для нового устройства", "a code for a new device", pairCommand},
		{"widget", "[--new]", "ключ виджета, нужен при сборке приложения для очков", "the widget's key, for building the glasses app", widgetCommand},
		{"project", "add|list|remove", "папки, в которых работают агенты", "folders in which agents work", projectCommand},
		{"task", `"text"`, "дать задачу агенту и смотреть, как он работает", "give an agent a task and watch it work", taskCommand},
		{"model", "install", "загрузить модель распознавания речи", "download the speech model", modelCommand},
		{"version", "", "версия", "the version", versionCommand},
	}
}

// errUsage means that a command was called in a wrong way; its help was shown.
var errUsage = errors.New("usage")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop) // a second Ctrl-C ends the program at once
	err := run(ctx, os.Args[1:], os.Stdout)
	switch {
	case err == nil || errors.Is(err, flag.ErrHelp):
	case errors.Is(err, errUsage):
		os.Exit(2)
	case ctx.Err() != nil:
		os.Exit(130)
	default:
		fmt.Fprintln(os.Stderr, "veqri:", message(err))
		os.Exit(1)
	}
}

// message leaves out the code of an error that is meant for the owner.
func message(err error) string {
	if known, ok := errors.AsType[*proto.Error](err); ok {
		return known.Message
	}
	return err.Error()
}

func run(ctx context.Context, args []string, out io.Writer) error {
	c, err := config.Load("")
	if err != nil {
		return err
	}
	e := env{config: c, lang: language(c), out: out}
	if len(args) == 0 {
		help(e)
		return errUsage
	}
	for _, command := range commands() {
		if command.name == args[0] {
			return command.run(ctx, e, args[1:])
		}
	}
	help(e)
	if name := strings.TrimLeft(args[0], "-"); name == "h" || name == "help" {
		return nil
	}
	return errUsage
}

func help(e env) {
	e.say("VEQRI: помощник для очков Even G2, который живёт на вашем компьютере.\n",
		"VEQRI: an assistant for Even G2 glasses that lives on your computer.\n")
	table := tabwriter.NewWriter(e.out, 0, 0, 3, ' ', 0)
	for _, c := range commands() {
		fmt.Fprintf(table, "  veqri %s %s\t%s\n", c.name, c.args, e.text(c.ru, c.en))
	}
	_ = table.Flush()
	e.say("\nПервый запуск: install, model install, tailnet up, project add, pair.",
		"\nFirst run: install, model install, tailnet up, project add, pair.")
}

// parse reads flags that may stand before, between and after the arguments, and
// returns the arguments.
func parse(e env, flags *flag.FlagSet, args []string, most int) ([]string, error) {
	flags.SetOutput(e.out)
	flags.Usage = func() {
		fmt.Fprintln(e.out, "veqri", flags.Name())
		flags.PrintDefaults()
	}
	var found []string
	for {
		if err := flags.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, errUsage
		}
		if args = flags.Args(); len(args) == 0 {
			break
		}
		found, args = append(found, args[0]), args[1:]
	}
	if len(found) > most {
		e.say("Лишнее: %s", "Too much: %s", strings.Join(found[most:], " "))
		return nil, errUsage
	}
	return found, nil
}

// none is for commands without arguments.
func none(e env, name string, args []string) error {
	_, err := parse(e, flag.NewFlagSet(name, flag.ContinueOnError), args, 0)
	return err
}
