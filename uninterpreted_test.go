// Copyright 2026 Dolthub, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package ishell

import (
	"bytes"
	"io"
	"regexp"
	"strings"
	"testing"

	"github.com/dolthub/readline"
	"github.com/stretchr/testify/assert"
)

const (
	ctrlC = "\x03"
	ctrlD = "\x04"
)

// shellEvent is one call to a shell handler.
type shellEvent struct {
	kind       string
	raw        string
	statements []string
	terminator string
}

// runSQLShell feeds |input| to a shell configured like dolt's SQL shell and returns the handler calls, leaving out
// the empty generic call that follows an EOF, and the prompt output. The shell stops at the end of |input|, which
// must follow every Ctrl-D in it.
func runSQLShell(t *testing.T, input string) ([]shellEvent, string) {
	t.Helper()
	var out bytes.Buffer
	shell := NewUninterpreted(&UninterpretedConfig{
		ReadlineConfig: &readline.Config{
			Prompt: "P> ",
			Stdin:  io.NopCloser(strings.NewReader(input)),
			Stdout: &out,
			Stderr: io.Discard,
			// Interactive mode prints prompts.
			ForceUseInteractive: true,
			FuncMakeRaw:         func() error { return nil },
			FuncExitRaw:         func() error { return nil },
			FuncGetWidth:        func() int { return 1000 },
		},
		LineTerminator:      ";",
		SpecialTerminators:  []string{`\g`, `\G`},
		CancelTerminator:    `\c`,
		AnyBackslashCommand: true,
		QuitKeywords:        []string{"quit", "exit"},
	})
	shell.SetMultiPrompt("M> ")
	var events []shellEvent
	eofs := 0
	shell.EOF(func(c *Context) {
		events = append(events, shellEvent{kind: "eof"})
		eofs++
		if eofs > strings.Count(input, ctrlD) {
			c.Stop()
		}
	})
	shell.Interrupt(func(c *Context, count int, line string) {
		events = append(events, shellEvent{kind: "interrupt", statements: statementTexts(c.Statements)})
	})
	shell.Uninterpreted(func(c *Context) {
		if c.Args[0] == "" && len(c.Statements) == 0 {
			return
		}
		events = append(events, shellEvent{kind: "command", raw: c.Args[0], statements: statementTexts(c.Statements), terminator: c.Terminator})
	})
	shell.Run()
	return events, out.String()
}

var promptRegex = regexp.MustCompile(`[PM]> `)

// prompts returns the prompt shown for each line in terminal output |out|, which redraws the line after each key.
func prompts(out string) string {
	var sb strings.Builder
	for _, line := range strings.Split(out, "\n") {
		sb.WriteString(promptRegex.FindString(line))
	}
	return sb.String()
}

func statementTexts(statements []Statement) []string {
	var got []string
	for _, st := range statements {
		got = append(got, st.Text)
	}
	return got
}

func command(raw string, terminator string, statements ...string) shellEvent {
	return shellEvent{kind: "command", raw: raw, statements: statements, terminator: terminator}
}

func TestUninterpretedStatements(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected []shellEvent
		quits    bool
	}{
		{
			name:     "multiple statements on one line",
			input:    "select null; select null;\n",
			expected: []shellEvent{command("select null; select null;", ";", "select null", "select null")},
		},
		{
			name:     "terminator in an open quote continues the statement",
			input:    "select ';\n';\n",
			expected: []shellEvent{command("select ';\n';", ";", "select ';\n'")},
		},
		{
			name:     "terminator in an open block comment continues the statement",
			input:    "select /* ;\n*/ 1;\n",
			expected: []shellEvent{command("select /* ;\n*/ 1;", ";", "select /* ;\n*/ 1")},
		},
		{
			name:     "terminator in a line comment continues the statement",
			input:    "select -- ;\n1;\n",
			expected: []shellEvent{command("select -- ;\n1;", ";", "select -- ;\n1")},
		},
		{
			name:     "hash comment with a quote",
			input:    "select 1 # don't\n;\n",
			expected: []shellEvent{command("select 1 # don't\n;", ";", "select 1 # don't\n")},
		},
		{
			name:  "double dash without whitespace is not a comment",
			input: "select 1--1;\nselect 9;\n",
			expected: []shellEvent{
				command("select 1--1;", ";", "select 1--1"),
				command("select 9;", ";", "select 9"),
			},
		},
		{
			name:     "backslash in backticks is not an escape",
			input:    "select `a\\`;\n",
			expected: []shellEvent{command("select `a\\`;", ";", "select `a\\`")},
		},
		{
			name:     "multi-line string",
			input:    "insert into t values ('a;\n\nb;');\n",
			expected: []shellEvent{command("insert into t values ('a;\n\nb;');", ";", "insert into t values ('a;\n\nb;')")},
		},
		{
			name:     "statement finished on a later line",
			input:    "select 1; select\n2;\n",
			expected: []shellEvent{command("select 1; select\n2;", ";", "select 1", "select\n2")},
		},
		{
			name:     "special terminator selects its statement",
			input:    "select 1; select 2\\G\n",
			expected: []shellEvent{command("select 1; select 2\\G", `\G`, "select 1", "select 2")},
		},
		{
			name:  "cancel does not leak the cancelled statement",
			input: "select 1\n\\c\nselect 2;\n",
			expected: []shellEvent{
				command("select 1\n\\c", `\c`),
				command("select 2;", ";", "select 2"),
			},
		},
		{
			name:     "cancel keeps statements ended before it",
			input:    "select 1; select 2 \\c\n",
			expected: []shellEvent{command("select 1; select 2 \\c", `\c`, "select 1")},
		},
		{
			name:     "cancel in a quote is text",
			input:    "select '\\c';\n",
			expected: []shellEvent{command("select '\\c';", ";", "select '\\c'")},
		},
		{
			name:  "blank lines stay with the next command",
			input: "\n\nselect 1;\n",
			expected: []shellEvent{
				command("\n\nselect 1;", ";", "select 1"),
			},
		},
		{
			name:  "comment lines are dropped",
			input: "-- a comment\n# another\n/* a third */\nselect 1;\n",
			expected: []shellEvent{
				command("select 1;", ";", "select 1"),
			},
		},
		{
			name:  "quit keyword after a comment line",
			input: "-- bye\nexit;\nselect 1;\n",
			quits: true,
		},
		{
			name:  "backslash command after a blank line",
			input: "\n\\tables\nselect 1;\n",
			expected: []shellEvent{
				command("\n\\tables", "", "\\tables"),
				command("select 1;", ";", "select 1"),
			},
		},
		{
			name:  "backslash command with a terminator",
			input: "\\tables;\n",
			expected: []shellEvent{
				command("\\tables;", ";", "\\tables"),
			},
		},
		{
			name:  "delimiter command",
			input: "delimiter $$\nselect 1; select 2$$\ndelimiter ;\nselect 3;\n",
			expected: []shellEvent{
				command("select 1; select 2$$", "$$", "select 1; select 2"),
				command("select 3;", ";", "select 3"),
			},
		},
		{
			name:  "quit keyword",
			input: "select 1;\nquit\nselect 2;\n",
			expected: []shellEvent{
				command("select 1;", ";", "select 1"),
			},
			quits: true,
		},
		{
			name:  "quit keyword in a statement is text",
			input: "select\nquit\n;\n",
			expected: []shellEvent{
				command("select\nquit\n;", ";", "select\nquit\n"),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			events, _ := runSQLShell(t, tt.input)
			if !tt.quits {
				tt.expected = append(tt.expected, shellEvent{kind: "eof"})
			}
			assert.Equal(t, tt.expected, events)
		})
	}
}

func TestUninterpretedPrompts(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{name: "empty line", input: "\nselect 1;\n", expected: "P> P> P> "},
		{name: "comment line", input: "-- x\nselect 1;\n", expected: "P> P> P> "},
		{name: "unterminated statement", input: "select 1\n;\n", expected: "P> M> P> "},
		{name: "open quote", input: "select ';\n';\n", expected: "P> M> P> "},
		{name: "open block comment", input: "/* abc\n*/\n", expected: "P> M> P> "},
		{name: "empty line in a statement", input: "select 1\n\n;\n", expected: "P> M> M> P> "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, out := runSQLShell(t, tt.input)
			assert.Equal(t, tt.expected, prompts(out))
		})
	}
}

func TestUninterpretedEOFInStatement(t *testing.T) {
	// One Ctrl-D discards an unfinished statement, and the input after it starts a new command.
	for _, unfinished := range []string{"select 'abc\n", "select \"abc\n", "/* abc\n", "select 1\n", "select 1 -- x\n"} {
		t.Run(unfinished, func(t *testing.T) {
			events, _ := runSQLShell(t, unfinished+ctrlD+"select 9;\n")
			assert.Equal(t, []shellEvent{
				{kind: "eof"},
				command("select 9;", ";", "select 9"),
				{kind: "eof"},
			}, events)
		})
	}
}

func TestUninterpretedInterruptInStatement(t *testing.T) {
	events, out := runSQLShell(t, "select 1; select 'a\nb\n"+ctrlC+"select 2;\n")
	assert.Equal(t, []shellEvent{
		{kind: "interrupt"},
		command("select 2;", ";", "select 2"),
		{kind: "eof"},
	}, events)
	assert.Equal(t, "P> M> M> P> P> ", prompts(out))
}
