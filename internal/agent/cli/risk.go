package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A risky request is shown with a second confirmation, and what publishes is a
// question whatever was allowed before. Nothing here allows anything. Programs
// and scripts are judged by their names, and in doubt the answer is yes.

var (
	// Programs that send to other machines. A program is written together with its
	// subcommand when only that one is meant.
	remote = set(`ssh ssh-copy-id scp sftp ftp telnet nc ncat socat rclone skopeo surge np mail mutt sendmail
		git-push git-send-pack git-send-email svn-commit svn-ci`)
	// Services with real data behind them. Looking is fine.
	services = set(`gh glab kubectl helm terraform tofu pulumi aws gcloud az fly flyctl vercel netlify
		wrangler firebase heroku ansible ansible-playbook doctl railway supabase fastlane eas altool
		notarytool gh-pages gsutil hub semantic-release`)
	looking = set(`get list ls describe logs log status version plan show diff whoami view checks
		search clone checkout validate fmt template help info dev lint`)
	// Words that name an act the outside sees, as a subcommand, a make target or
	// a script. See acts for "release".
	publishing = set("publish unpublish deploy upload push yank ship submit")
	accounts   = set("login logout token")
	// Programs that reach other programs or the whole system.
	reaching = set(`open sudo doas su gpg security osascript launchctl crontab at defaults diskutil dd
		shutdown reboot halt kill killall pkill systemctl csrutil spctl tccutil nvram networksetup
		git-credential`)
	// Programs whose arguments are only text or names.
	texts = set(`echo printf grep egrep rg ag cat head tail less ls sed awk jq wc diff sort cd test [ [[
		true false export which type for case select function find pytest jest vitest go-test cargo-test
		npm-test pnpm-test yarn-test bun-test deno-test swift-test dotnet-test flutter-test playwright-test
		command--v dotnet-publish`)  // the last one builds
	changing = set("rm rmdir unlink shred trash mv tee truncate chmod chown chflags touch mkdir")
	copying  = set("cp ln install rsync") // only the last argument is written to
	// Programs and words of the shell that run the command after them.
	wrappers = set(`env command exec nohup time nice timeout gtimeout stdbuf xargs builtin caffeinate sudo doas
		! if then elif else while until do npx bunx xcrun npm-exec pnpm-exec pnpm-dlx yarn-exec yarn-dlx
		bun-x bundle-exec uv-run poetry-run pipx-run`)
	inlineCode = set("python python3 node deno bun perl ruby php swift tsx ts-node osascript")
	packages   = set("npm pnpm yarn bun")
	gitOptions = set("-C -c --git-dir --work-tree --namespace") // their value is the next word
	// Commands of git that can run another one or push by themselves.
	gitRuns    = set("lfs subtree submodule flow rebase bisect")
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	numeric    = regexp.MustCompile(`^[0-9.]+[smhd]?$`)
	skipped    = regexp.MustCompile(`^(-.*|[0-9.]+[smhd]?|[A-Z][A-Z0-9_]*|\{\}|%)$`) // between a wrapper and the command
	camel      = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	buildKind  = regexp.MustCompile(`^--?(c|config|configuration|profile|buildtype|mode)$`)
	// A push or the like in code, in a script or in an option, but not in a comment.
	pushing   = regexp.MustCompile(`(?m)^[^#\n]*\b(git|npm|pnpm|yarn|bun|cargo|gem|twine|docker|podman|vercel|netlify|wrangler|firebase|fly)\b\W+(push|publish|deploy|upload)\b`)
	sending   = regexp.MustCompile(`^(-[a-zA-Z]*[dFTuXK].*|--(data|form|json|upload-file|post-|body-|request|method|oauth|config).*|--user(=.*)?)$`)
	reading   = regexp.MustCompile(`^(-[a-zA-Z]*X|--(request|method))[= ]?(GET|HEAD)\b`)
	keyFiles  = regexp.MustCompile(`(^|[/=@])(\.(ssh|aws|gnupg|kube|docker)(/|$)|\.(netrc|npmrc|pypirc|git-credentials|env)(\.|$)|id_(rsa|ed25519|ecdsa)|auth\.json$|Keychains/)|\.(pem|p12|jks|keystore)$`)
	keyWords  = regexp.MustCompile(`(?i)(^|[^a-z])(credentials?|secrets?|passw(or)?d|api[_-]?key|(access|auth|refresh|bearer)[_-]?token)([^a-z]|$)`)
	keyVars   = regexp.MustCompile(`(?i)^[a-z0-9_]*(token|secret|passw|key)[a-z0-9_]*=`)
	looksOnly = regexp.MustCompile(`^([Gg]et|[Ll]ist|[Ss]earch|[Rr]ead|[Ff]etch|[Ff]ind|[Qq]uery|[Vv]iew|[Dd]escribe|[Ll]ookup|[Rr]esolve|[Ss]how|[Cc]ount)([A-Z_-]|$)`)
)

// Publishes reports whether a shell command pushes, deploys, uploads or sends
// something. It is quiet about everything that the sandbox stops anyway. The
// command starts in dir, the project.
func Publishes(command, dir string) bool {
	all, ok := programs(command)
	at := place{cwd: dir, dir: dir}
	return !ok || slices.ContainsFunc(all, at.publishes)
}

// RiskyCommand reports whether a shell command does more than work on the
// project in dir: publishes, deletes elsewhere, uses credentials or
// administrator rights. cwd is where it starts.
func RiskyCommand(command, cwd, dir string) bool {
	all, ok := programs(command)
	at := place{cwd: cwd, dir: dir}
	return !ok || slices.ContainsFunc(all, func(p program) bool { return at.publishes(p) || at.risky(p) })
}

// program is a simple command taken apart.
type program struct {
	path string // as it was written
	name string // without its folder
	args []string
	env  []string // assignments before the name
	*simple
}

func (p program) in(names map[string]bool) bool {
	return names[p.name] || len(p.args) > 0 && names[p.name+"-"+p.args[0]]
}

// programs lists what a line runs, also through a wrapper, a shell or find. ok is
// false when it cannot be told.
func programs(line string) (all []program, ok bool) {
	commands, ok := parse(line)
	for _, c := range commands {
		more, fine := c.programs()
		all, ok = append(all, more...), ok && fine
	}
	return all, ok
}

func (c *simple) programs() (all []program, ok bool) {
	p := program{simple: c}
	words := c.words
	for len(words) > 0 && assignment.MatchString(words[0]) {
		p.env, words = append(p.env, words[0]), words[1:]
	}
	if len(words) == 0 {
		return []program{p}, true
	}
	p.path, p.name, p.args = words[0], filepath.Base(words[0]), words[1:]
	if p.name == "git" {
		for len(p.args) > 0 && strings.HasPrefix(p.args[0], "-") {
			if len(p.args) > 1 && gitOptions[p.args[0]] {
				p.args = p.args[1:]
			}
			p.args = p.args[1:]
		}
	}

	var inner []string // a command
	script := ""       // a shell line
	switch {
	case p.in(wrappers) && !p.in(texts):
		inner, p.args = p.args, nil
		if !wrappers[p.name] {
			inner = inner[1:]
		}
		for len(inner) > 0 && skipped.MatchString(inner[0]) {
			inner = inner[1:]
		}
		if p.name == "xargs" {
			inner = append(slices.Clone(inner), "$()") // the names come from somewhere else
		}
	case p.name == "find":
		if i := slices.IndexFunc(p.args, func(arg string) bool {
			return strings.HasPrefix(arg, "-exec") || strings.HasPrefix(arg, "-ok")
		}); i >= 0 {
			inner = p.args[i+1:]
		}
	case p.name == "eval":
		script, p.args = strings.Join(p.args, " "), nil
	case shells[p.name]:
		if i := slices.IndexFunc(p.args, func(arg string) bool {
			return strings.HasPrefix(arg, "-") && strings.HasSuffix(arg, "c")
		}); i >= 0 && i+1 < len(p.args) {
			script, p.args = p.args[i+1], p.args[:i]
		} else if slices.Contains(p.args, "-s") || !slices.ContainsFunc(p.args, isWord) {
			if c.piped {
				return nil, false // curl … | sh
			}
			script = c.input
		}
	}
	all = []program{p}
	if len(inner) > 0 {
		more, ok := (&simple{words: inner, input: c.input, piped: c.piped}).programs()
		return append(all, more...), ok
	}
	more, ok := programs(script)
	return append(all, more...), ok
}

func isWord(arg string) bool { return !strings.HasPrefix(arg, "-") }

func (at *place) publishes(p program) bool {
	words := append([]string{p.name}, p.args...)
	switch {
	case p.name == "cd":
		if len(p.args) == 1 {
			at.cwd = at.resolve(p.args[0])
		}
		return false
	case p.in(remote), strings.Contains(p.name, "$"), slices.Contains(p.args, "--push"): // only the shell knows what "$" is
		return true
	case p.name == "git":
		return len(p.args) > 0 && (strings.Contains(p.args[0], "$") || gitRuns[p.args[0]] &&
			slices.ContainsFunc(p.args[1:], func(arg string) bool { return arg == "push" || arg == "publish" || pushing.MatchString(arg) }))
	case services[p.name]:
		return !p.looks()
	case p.name == "curl", p.name == "wget":
		for i, arg := range p.args {
			if sending.MatchString(arg) && !reading.MatchString(strings.Join(p.args[i:min(i+2, len(p.args))], " ")) {
				return true
			}
		}
		return false
	case p.name == "http", p.name == "https", p.name == "xh":
		return len(p.args) != 1
	case p.name == "rsync":
		return slices.ContainsFunc(p.args, func(arg string) bool { return strings.Contains(arg, ":") }) // another machine
	case p.in(texts), changing[p.name], copying[p.name]:
		return false
	case slices.ContainsFunc(append(words, p.input, at.script(p)), pushing.MatchString):
		return true
	case shells[p.name], p.name == "source", p.name == ".", inlineCode[p.name]:
		i := slices.IndexFunc(p.args, func(arg string) bool { return isWord(arg) && arg != "run" })
		if i < 0 {
			return false
		}
		words = words[1+i:]
	}
	script := filepath.Base(words[0])
	words[0] = strings.TrimSuffix(script, filepath.Ext(script))
	return acts(words)
}

// script returns what a program is told to do by a file of the project: a script,
// the target of a Makefile or a script of an npm package. It does not follow what
// these call in turn.
func (at *place) script(p program) string {
	args := slices.DeleteFunc(slices.Clone(p.args), func(arg string) bool { return !isWord(arg) || arg == "run" })
	switch {
	case p.name == "make":
		text := at.read("Makefile")
		for i, target := range args {
			args[i] = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(target) + `\s*:.*(\n\t.*)*`).FindString(text)
		}
		return strings.Join(args, "\n")
	case strings.Contains(p.path, "/"):
		return at.read(p.path)
	case len(args) == 0:
		return ""
	case packages[p.name]:
		var file struct{ Scripts map[string]string }
		_ = json.Unmarshal([]byte(at.read("package.json")), &file)
		return file.Scripts["pre"+args[0]] + "\n" + file.Scripts[args[0]] + "\n" + file.Scripts["post"+args[0]]
	case shells[p.name], p.name == "source", p.name == ".", inlineCode[p.name]:
		return at.read(args[0])
	}
	return ""
}

// read returns the text of a file of the project, or "" for anything else.
func (at *place) read(path string) string {
	path = at.resolve(path)
	if info, err := os.Stat(path); err != nil || !at.open(path) || !info.Mode().IsRegular() || info.Size() > 256<<10 {
		return ""
	}
	text, _ := os.ReadFile(path)
	return string(text)
}

// looks reports whether the subcommand of a service only shows something.
func (p program) looks() bool {
	return slices.ContainsFunc(p.args[:min(2, len(p.args))], func(arg string) bool { return looking[strings.TrimLeft(arg, "-")] })
}

// acts looks for "deploy", "deploy:prod" or "publishReleaseBundle" among words
// that are neither options, files nor prose. "test:upload" is a test, and
// "release" alone is an act, but "assembleRelease" and "-c release" are builds.
func acts(words []string) bool {
	for i, word := range words {
		if !isWord(word) || strings.ContainsAny(word, "/. ") {
			continue
		}
		parts := strings.FieldsFunc(strings.ToLower(camel.ReplaceAllString(word, "$1-$2")), func(r rune) bool {
			return strings.ContainsRune(":-_", r)
		})
		switch {
		case len(parts) == 0 || parts[0] == "test":
		case parts[0] == "release" && (i == 0 || !buildKind.MatchString(words[i-1])),
			slices.ContainsFunc(parts, func(part string) bool { return publishing[part] }):
			return true
		}
	}
	return false
}

// place is where a command runs; cd moves it.
type place struct{ cwd, dir string }

// risky reports whether a program reaches beyond the project on this computer. It
// comes after publishes, which follows cd.
func (at *place) risky(p program) bool {
	args := p.args
	if slices.ContainsFunc(p.writes, at.outside) || slices.ContainsFunc(p.env, keyVars.MatchString) || slices.ContainsFunc(args, secret) {
		return true
	}
	switch name := p.name; {
	case p.in(reaching), strings.HasPrefix(name, "mkfs"):
		return true
	case inlineCode[name]:
		if len(args) == 0 || slices.ContainsFunc(args, func(arg string) bool {
			return arg == "-" || arg == "-c" || arg == "-e" || arg == "--eval" || arg == "eval"
		}) {
			return true
		}
	case name == "curl", name == "wget":
		if slices.ContainsFunc(args, func(arg string) bool { return strings.Contains(strings.ToLower(arg), "authorization:") }) {
			return true
		}
	case name == "git":
		return len(args) > 1 && (args[0] == "config" && (slices.Contains(args, "--global") || slices.Contains(args, "--system")) ||
			args[0] == "remote" && args[1] != "-v" && args[1] != "show" && args[1] != "get-url")
	case name == "brew":
		return !p.looks()
	case name == "find":
		return len(args) > 0 && at.outside(args[0]) && slices.ContainsFunc(args, func(arg string) bool {
			return arg == "-delete" || strings.HasPrefix(arg, "-exec") || strings.HasPrefix(arg, "-ok")
		})
	case changing[name], shells[name], name == "source", name == ".":
		return slices.ContainsFunc(args, func(arg string) bool { return isWord(arg) && at.outside(arg) })
	case copying[name]:
		return len(args) > 0 && at.outside(args[len(args)-1])
	case name == "sed" && slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "-i") }):
	case texts[name]:
		return false
	case slices.Contains(args, "--global"), slices.Contains(args, "-g") && strings.HasPrefix(name, "npm"):
		return true
	}
	return at.leaves(args) || len(args) > 0 && accounts[args[0]]
}

// leaves reports whether one of the words is a path outside the project.
func (at *place) leaves(words []string) bool {
	return slices.ContainsFunc(words, func(word string) bool {
		if strings.HasPrefix(word, "-") {
			_, word, _ = strings.Cut(word, "=")
		}
		return (strings.HasPrefix(word, "/") || strings.HasPrefix(word, "~") || strings.HasPrefix(word, "..")) && at.outside(word)
	})
}

func secret(word string) bool {
	return !strings.Contains(word, " ") && (keyFiles.MatchString(word) || keyWords.MatchString(word))
}

// resolve returns the real path a word stands for.
func (at *place) resolve(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, _ := os.UserHomeDir()
		path = filepath.Join(home, path[1:])
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(at.cwd, path)
	}
	return Real(path)
}

// outside reports whether a word of a command is a path that leaves the project.
func (at *place) outside(word string) bool {
	if strings.Contains(word, "$") || strings.HasPrefix(word, "~") && word != "~" && !strings.HasPrefix(word, "~/") {
		return true // only the shell knows
	}
	if word == "/dev/null" || word == "/dev/stdout" || word == "/dev/stderr" || numeric.MatchString(word) {
		return false
	}
	return !at.open(at.resolve(word))
}

// open reports whether a real path is in the project. Folders for temporary files
// are open to both agents anyway.
func (at *place) open(path string) bool {
	return slices.ContainsFunc([]string{at.dir, "/tmp", "/private/tmp", "/var/folders", "/private/var/folders"},
		func(dir string) bool { return within(path, dir) })
}

func within(path, dir string) bool {
	return dir != "" && (path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/"))
}

// RiskyWrite reports whether changing a file matters beyond the project: it is
// somewhere else, maybe behind a link, holds credentials, or tells git or an
// agent what to run.
func RiskyWrite(path, dir string) bool {
	at := place{cwd: dir, dir: dir}
	real := at.resolve(path)
	if !at.open(real) || keyFiles.MatchString(path) || keyFiles.MatchString(real) {
		return true
	}
	for part := range strings.SplitSeq(Rel(real, dir), "/") {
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

// Real resolves links, because the agents report the real paths of files. The end
// of the path may not exist yet.
func Real(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved
	}
	path = filepath.Clean(path)
	if parent := filepath.Dir(path); parent != path {
		return filepath.Join(Real(parent), filepath.Base(path))
	}
	return path
}

// Rel shortens a path inside the project.
func Rel(path, dir string) string {
	if within(path, dir) && path != dir {
		return path[len(strings.TrimSuffix(dir, "/"))+1:]
	}
	return path
}
