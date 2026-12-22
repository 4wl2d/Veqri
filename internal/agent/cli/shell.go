package cli

import (
	"path/filepath"
	"strings"
)

// simple is one command of a shell line.
type simple struct {
	words  []string
	writes []string // files its output is redirected to
	input  string   // the text of a here-document
	piped  bool     // it reads what the command before it prints
}

// parse splits a shell line into its simple commands, including those inside
// $(…) and backticks. ok is false when the line cannot be followed.
func parse(line string) (commands []*simple, ok bool) {
	p := parser{line: line}
	ok = p.list(0)
	return p.commands, ok
}

type parser struct {
	line     string
	at       int
	commands []*simple
	waiting  []document // their texts begin after the end of the line
}

// document is a here-document: <<EOF.
type document struct {
	end    string
	tabs   bool // <<- allows tabs before the end
	quoted bool // nothing in the text is replaced
	reader *simple
}

// list reads commands up to the closing bracket or backtick, or to the end of
// the text when closing is 0.
func (p *parser) list(closing byte) bool {
	current := &simple{}
	var word strings.Builder
	started := false // a word has begun, maybe an empty one
	quoted := false  // a part of it is in quotes
	double := false  // inside "…"
	operator := ""   // what the next word is for: < > << <<- <<<
	endWord := func() {
		if !started {
			return
		}
		switch text := word.String(); operator {
		case "":
			current.words = append(current.words, text)
		case ">":
			current.writes = append(current.writes, text)
		case "<<", "<<-":
			p.waiting = append(p.waiting, document{text, operator == "<<-", quoted, current})
		case "<<<":
			current.input = text
		}
		word.Reset()
		started, quoted, operator = false, false, ""
	}
	endCommand := func(piped bool) {
		endWord()
		if len(current.words) > 0 || len(current.writes) > 0 {
			p.commands = append(p.commands, current)
		}
		current = &simple{piped: piped}
	}

	for ; p.at < len(p.line); p.at++ {
		c, rest := p.line[p.at], p.line[p.at:]
		switch {
		case closing != 0 && c == closing && (c == '`' || !double):
			endCommand(false)
			return !double
		case c == '\\':
			if p.at++; p.at < len(p.line) && p.line[p.at] != '\n' {
				word.WriteByte(p.line[p.at])
				started, quoted = true, true
			}
		case c == '"':
			double = !double
			started, quoted = true, true
		case c == '\'' && !double:
			end := strings.IndexByte(rest[1:], '\'')
			if end < 0 {
				return false
			}
			word.WriteString(rest[1 : 1+end])
			started, quoted = true, true
			p.at += 1 + end
		case strings.HasPrefix(rest, "$(("): // arithmetic
			end := strings.Index(rest, "))")
			if end < 0 {
				return false
			}
			word.WriteString("$()")
			started = true
			p.at += end + 1
		case c == '`', strings.HasPrefix(rest, "$("), !double && (strings.HasPrefix(rest, "<(") || strings.HasPrefix(rest, ">(")):
			until := byte('`')
			if c != '`' {
				until = ')'
				p.at++
			}
			p.at++
			if !p.list(until) {
				return false
			}
			word.WriteString("$()")
			started = true
		case double:
			word.WriteByte(c)
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case c == '#' && !started:
			end := strings.IndexByte(rest, '\n')
			if end < 0 {
				end = len(rest)
			}
			p.at += end - 1
		case c == '>':
			if started && strings.Trim(word.String(), "0123456789") == "" {
				word.Reset() // the number of a stream: 2>file
				started = false
			}
			endWord()
			operator = ">"
			for p.at+1 < len(p.line) && strings.IndexByte(">|&", p.line[p.at+1]) >= 0 {
				p.at++
			}
		case c == '<':
			endWord()
			operator = "<"
			for _, longer := range []string{"<<<", "<<-", "<<", "<&"} {
				if strings.HasPrefix(rest, longer) {
					operator = longer
					p.at += len(longer) - 1
					break
				}
			}
		case strings.HasPrefix(rest, "&>"): // &>file
			endWord()
		case c == '|':
			endCommand(!strings.HasPrefix(rest, "||"))
		case c == '\n':
			endCommand(false)
			if !p.documents() {
				return false
			}
		case c == '(':
			endCommand(false)
			p.at++
			if !p.list(')') {
				return false
			}
		case strings.IndexByte(";&){}", c) >= 0:
			if (c == '{' || c == '}') && (started || (p.at+1 < len(p.line) && !strings.ContainsRune(" ;\n", rune(p.line[p.at+1])))) {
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
	return !double && closing == 0
}

// documents reads the texts that begin on the next line and stops at the end of
// the last one.
func (p *parser) documents() bool {
	for _, d := range p.waiting {
		var text strings.Builder
		for p.at+1 < len(p.line) {
			line, _, _ := strings.Cut(p.line[p.at+1:], "\n")
			p.at += 1 + len(line)
			if d.tabs {
				line = strings.TrimLeft(line, "\t")
			}
			if line == d.end {
				break
			}
			text.WriteString(line + "\n")
		}
		d.reader.input = text.String()
		if d.quoted {
			continue
		}
		// The shell runs what is in $(…), as it does inside quotes. The text itself
		// is the last word.
		inside, ok := parse(`"` + strings.ReplaceAll(d.reader.input, `"`, `\"`) + `"`)
		if !ok {
			return false
		}
		p.commands = append(p.commands, inside[:len(inside)-1]...)
	}
	p.waiting = nil
	return true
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
