package cli

import (
	"path/filepath"
	"strings"
)

// simple is one command of a shell line.
type simple struct {
	words  []string
	writes []string // files its output is redirected to
	piped  bool     // it reads what the command before it prints
}

// parse splits a shell line into its simple commands, including those inside
// $(…) and backticks. ok is false when the line cannot be followed.
func parse(line string) (commands []simple, ok bool) {
	var current simple
	var word strings.Builder
	started := false  // a word has begun, maybe an empty one
	redirect := false // the next word is a file that is written to
	skip := false     // the next word is a file that is read
	endWord := func() {
		if !started {
			return
		}
		switch text := word.String(); {
		case redirect:
			current.writes = append(current.writes, text)
		case !skip:
			current.words = append(current.words, text)
		}
		word.Reset()
		started, redirect, skip = false, false, false
	}
	endCommand := func(piped bool) {
		endWord()
		if len(current.words) > 0 || len(current.writes) > 0 {
			commands = append(commands, current)
		}
		current = simple{piped: piped}
	}
	inner := func(text string) bool {
		nested, ok := parse(text)
		commands = append(commands, nested...)
		return ok
	}

	double := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		rest := line[i:]
		switch {
		case c == '\\':
			i++
			if i < len(line) && line[i] != '\n' {
				word.WriteByte(line[i])
				started = true
			}
		case c == '"':
			double = !double
			started = true
		case c == '\'' && !double:
			end := strings.IndexByte(rest[1:], '\'')
			if end < 0 {
				return commands, false
			}
			word.WriteString(rest[1 : 1+end])
			started = true
			i += 1 + end
		case strings.HasPrefix(rest, "$(") || (!double && (strings.HasPrefix(rest, "<(") || strings.HasPrefix(rest, ">("))):
			end := closing(rest[1:])
			if end < 0 || !inner(rest[2:1+end]) {
				return commands, false
			}
			word.WriteString("$()")
			started = true
			i += 1 + end
		case c == '`':
			end := strings.IndexByte(rest[1:], '`')
			if end < 0 || !inner(rest[1:1+end]) {
				return commands, false
			}
			word.WriteString("$()")
			started = true
			i += 1 + end
		case double:
			word.WriteByte(c)
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case c == '#' && !started:
			end := strings.IndexByte(rest, '\n')
			if end < 0 {
				end = len(rest)
			}
			i += end - 1
		case c == '>':
			if started && strings.Trim(word.String(), "0123456789") == "" {
				word.Reset() // the number of a stream: 2>file
				started = false
			}
			endWord()
			redirect = true
			for i+1 < len(line) && strings.IndexByte(">|&", line[i+1]) >= 0 {
				i++
			}
		case c == '<':
			endWord()
			skip = true
			for i+1 < len(line) && strings.IndexByte("<-&", line[i+1]) >= 0 {
				i++
			}
		case c == '&' && i+1 < len(line) && line[i+1] == '>': // &>file
			endWord()
		case c == '|':
			endCommand(!strings.HasPrefix(rest, "||"))
		case strings.IndexByte(";&\n(){}", c) >= 0:
			if (c == '{' || c == '}') && (started || (i+1 < len(line) && !strings.ContainsRune(" ;\n", rune(line[i+1])))) {
				word.WriteByte(c) // part of a word: {a,b}
				started = true
				continue
			}
			endCommand(false)
		default:
			word.WriteByte(c)
			started = true
		}
	}
	endCommand(false)
	return commands, !double
}

// closing returns the index of the bracket that closes text[0].
func closing(text string) int {
	depth := 0
	var quote byte
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case c == '\\' && quote != '\'':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return -1
}

// Unwrap returns the command inside `/bin/zsh -lc '…'`.
func Unwrap(command string) string {
	commands, ok := parse(command)
	if ok && len(commands) == 1 {
		if w := commands[0].words; len(w) == 3 && shells[filepath.Base(w[0])] && strings.HasPrefix(w[1], "-") && strings.HasSuffix(w[1], "c") {
			return w[2]
		}
	}
	return command
}

var shells = set("sh bash zsh dash fish ksh")

func set(words string) map[string]bool {
	m := map[string]bool{}
	for _, word := range strings.Fields(words) {
		m[word] = true
	}
	return m
}
