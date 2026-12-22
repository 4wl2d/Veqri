package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A risky request is shown with a second confirmation. These rules only have to
// be right about which one deserves it: the agent has asked already, and nothing
// here allows anything. In doubt a command is risky.

var (
	// Programs that reach other machines, other programs or the whole system.
	reaching = set(`open sudo doas su ssh scp sftp ftp telnet nc ncat socat gpg security osascript
		launchctl crontab at defaults diskutil dd shutdown reboot halt kill killall pkill systemctl
		csrutil spctl tccutil nvram networksetup rclone mail sendmail eval`)
	// Services with real data behind them. Looking is fine.
	services = set(`gh glab kubectl helm terraform tofu pulumi aws gcloud az fly flyctl vercel netlify
		wrangler firebase heroku ansible ansible-playbook doctl railway supabase brew`)
	looking = set(`get list ls describe logs log status version plan show diff whoami view checks
		search clone checkout validate fmt template help info`)
	// Words that name an act the outside sees, as a subcommand, a make target or
	// a script.
	publishing = set("publish unpublish deploy release upload push yank login logout token")
	// Programs whose arguments are only text.
	texts = set(`echo printf grep egrep rg ag cat head tail less ls sed awk jq wc diff sort cd test
		true false export which type`)
	changing   = set("rm rmdir unlink shred trash mv tee truncate chmod chown chflags touch mkdir")
	copying    = set("cp ln install rsync") // only the last argument is written to
	wrappers   = set("env command exec nohup time nice timeout gtimeout stdbuf xargs builtin caffeinate")
	inlineCode = set("python python3 node deno bun perl ruby php swift")
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	numeric    = regexp.MustCompile(`^[0-9.]+[smhd]?$`)
	sending    = regexp.MustCompile(`^(-[a-zA-Z]*[dFTuX].*|--(data|form|json|upload-file|post-|body-|request|method|oauth).*|--user(=.*)?)$`)
	reading    = regexp.MustCompile(`^(-[a-zA-Z]*X|--(request|method)=)(GET|HEAD)$`)
	keyFiles   = regexp.MustCompile(`(^|[/=@])(\.(ssh|aws|gnupg|kube|docker)(/|$)|\.(netrc|npmrc|pypirc|git-credentials|env)(\.|$)|id_(rsa|ed25519|ecdsa)|auth\.json$|Keychains/)|\.(pem|p12|jks|keystore)$`)
	keyWords   = regexp.MustCompile(`(?i)(^|[^a-z])(credentials?|secrets?|passw(or)?d|api[_-]?key|(access|auth|refresh|bearer)[_-]?token)([^a-z]|$)`)
	keyVars    = regexp.MustCompile(`(?i)^[a-z0-9_]*(token|secret|passw|key)[a-z0-9_]*=`)
	looksOnly  = regexp.MustCompile(`^([Gg]et|[Ll]ist|[Ss]earch|[Rr]ead|[Ff]etch|[Ff]ind|[Qq]uery|[Vv]iew|[Dd]escribe|[Ll]ookup|[Rr]esolve|[Ss]how|[Cc]ount)([A-Z_-]|$)`)
)

// RiskyCommand reports whether a shell command does more than work on the
// project in dir: publishes, sends, deletes elsewhere, uses credentials or
// administrator rights. cwd is where it starts.
func RiskyCommand(command, cwd, dir string) bool {
	commands, ok := parse(command)
	if !ok {
		return true
	}
	at := place{cwd: cwd, dir: dir}
	return slices.ContainsFunc(commands, at.risky)
}

// place is where a command runs; cd moves it.
type place struct{ cwd, dir string }

func (p *place) risky(c simple) bool {
	if slices.ContainsFunc(c.writes, p.outside) {
		return true
	}
	words := c.words
	for len(words) > 0 && assignment.MatchString(words[0]) {
		if keyVars.MatchString(words[0]) {
			return true
		}
		words = words[1:]
	}
	if len(words) == 0 {
		return false
	}
	name, args := filepath.Base(words[0]), words[1:]
	if wrappers[name] {
		for len(args) > 0 && (strings.HasPrefix(args[0], "-") || assignment.MatchString(args[0]) || numeric.MatchString(args[0])) {
			args = args[1:]
		}
		if name == "xargs" && len(args) > 0 && (changing[filepath.Base(args[0])] || copying[filepath.Base(args[0])]) {
			return true // the names come from somewhere else
		}
		return p.risky(simple{words: args, piped: c.piped})
	}
	if slices.ContainsFunc(args, secret) {
		return true
	}

	switch {
	case reaching[name], strings.HasPrefix(name, "mkfs"), strings.HasPrefix(words[0], "$"):
		return true
	case name == "cd":
		if len(args) == 1 {
			p.cwd = p.resolve(args[0])
		}
		return false
	case shells[name], name == "source", name == ".":
		return p.riskyShell(args, c.piped)
	case inlineCode[name]:
		return c.piped && len(args) == 0 || slices.ContainsFunc(args, func(arg string) bool {
			return arg == "-" || arg == "-c" || arg == "-e" || arg == "--eval" || arg == "eval"
		}) || publishes(args)
	case name == "curl", name == "wget":
		return slices.ContainsFunc(args, func(arg string) bool {
			return sending.MatchString(arg) && !reading.MatchString(arg) ||
				strings.Contains(strings.ToLower(arg), "authorization:")
		}) || p.leaves(args)
	case name == "http", name == "https", name == "xh":
		return len(args) != 1
	case name == "git":
		return p.riskyGit(args)
	case services[name]:
		return !slices.ContainsFunc(args[:min(2, len(args))], func(arg string) bool { return looking[arg] })
	case name == "find":
		i := slices.IndexFunc(args, func(arg string) bool {
			return arg == "-delete" || strings.HasPrefix(arg, "-exec") || strings.HasPrefix(arg, "-ok")
		})
		if i < 0 {
			return false
		}
		return len(args) > 0 && p.outside(args[0]) ||
			args[i] != "-delete" && p.risky(simple{words: slices.DeleteFunc(slices.Clone(args[i+1:]), func(arg string) bool { return arg == "{}" })})
	case changing[name]:
		return slices.ContainsFunc(args, func(arg string) bool {
			return !strings.HasPrefix(arg, "-") && p.outside(arg)
		})
	case copying[name]:
		return len(args) > 0 && p.outside(args[len(args)-1]) || slices.ContainsFunc(args, func(arg string) bool {
			return strings.Contains(arg, ":") // another machine
		})
	case name == "sed" && slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "-i") }):
		return p.leaves(args)
	case texts[name]:
		return false
	case slices.Contains(args, "--global"), slices.Contains(args, "-g") && strings.HasPrefix(name, "npm"):
		return true
	}
	return p.leaves(args) || publishes(append([]string{strings.TrimSuffix(name, filepath.Ext(name))}, args...))
}

// leaves reports whether one of the words is a path outside the project.
func (p *place) leaves(words []string) bool {
	return slices.ContainsFunc(words, func(word string) bool {
		if strings.HasPrefix(word, "-") {
			_, word, _ = strings.Cut(word, "=")
		}
		return (strings.HasPrefix(word, "/") || strings.HasPrefix(word, "~") || strings.HasPrefix(word, "..")) && p.outside(word)
	})
}

func (p *place) riskyShell(args []string, piped bool) bool {
	for i, arg := range args {
		if strings.HasPrefix(arg, "-") && strings.HasSuffix(arg, "c") && i+1 < len(args) {
			return RiskyCommand(args[i+1], p.cwd, p.dir)
		}
	}
	if len(args) == 0 {
		return piped // curl … | sh
	}
	return p.outside(args[0]) || publishes([]string{strings.TrimSuffix(filepath.Base(args[0]), filepath.Ext(args[0]))})
}

func (p *place) riskyGit(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "-C" || arg == "-c":
			i++
		case strings.HasPrefix(arg, "-"):
		case arg == "push" || arg == "send-email" || arg == "credential":
			return true
		case arg == "config":
			return slices.Contains(args, "--global") || slices.Contains(args, "--system")
		case arg == "lfs" || arg == "subtree":
			return slices.Contains(args, "push")
		case arg == "remote":
			return i+1 < len(args) && args[i+1] != "-v" && args[i+1] != "show" && args[i+1] != "get-url"
		default:
			return false
		}
	}
	return false
}

// publishes looks for "deploy", "deploy:prod" or "release-app" among words that
// are neither options, paths nor prose.
func publishes(words []string) bool {
	return slices.ContainsFunc(words, func(word string) bool {
		if strings.HasPrefix(word, "-") || strings.ContainsAny(word, "/ ") {
			return false
		}
		return slices.ContainsFunc(strings.FieldsFunc(word, func(r rune) bool {
			return strings.ContainsRune(":-_.", r)
		}), func(part string) bool { return publishing[part] })
	})
}

func secret(word string) bool {
	return !strings.Contains(word, " ") && (keyFiles.MatchString(word) || keyWords.MatchString(word))
}

func (p *place) resolve(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, _ := os.UserHomeDir()
		path = filepath.Join(home, path[1:])
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(p.cwd, path)
	}
	return filepath.Clean(path)
}

// outside reports whether a path leaves the project. Folders for temporary files
// are open to both agents anyway.
func (p *place) outside(path string) bool {
	if strings.Contains(path, "$") || strings.HasPrefix(path, "~") && path != "~" && !strings.HasPrefix(path, "~/") {
		return true // only the shell knows
	}
	if path == "/dev/null" || path == "/dev/stdout" || path == "/dev/stderr" || numeric.MatchString(path) {
		return false
	}
	path = p.resolve(path)
	for _, dir := range []string{p.dir, "/tmp", "/private/tmp", "/var/folders", "/private/var/folders"} {
		if within(path, dir) {
			return false
		}
	}
	return true
}

func within(path, dir string) bool {
	return dir != "" && (path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/"))
}

// RiskyWrite reports whether changing a file matters beyond the project: it is
// somewhere else, holds credentials, or tells git or an agent what to run.
func RiskyWrite(path, dir string) bool {
	p := place{cwd: dir, dir: dir}
	if p.outside(path) || keyFiles.MatchString(path) {
		return true
	}
	for part := range strings.SplitSeq(Rel(path, dir), "/") {
		switch part {
		case ".git", ".claude", ".codex", ".agents", ".mcp.json":
			return true
		}
	}
	return false
}

// RiskyRead reports whether a file may hold credentials.
func RiskyRead(path string) bool { return secret(path) }

// RiskyTool judges a tool of another program by its name: "search_events" only
// looks, "send_message" does not.
func RiskyTool(name string) bool {
	return !looksOnly.MatchString(name[strings.LastIndexAny(name, ".:/")+1:])
}

// Real resolves links, because the agents report the real paths of files.
func Real(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

// Rel shortens a path inside the project.
func Rel(path, dir string) string {
	if within(path, dir) && path != dir {
		return path[len(strings.TrimSuffix(dir, "/"))+1:]
	}
	return path
}
