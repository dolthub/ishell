// Copyright 2020-2026 Dolthub, Inc.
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
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var shellScannerConfig = ScannerConfig{
	SpecialTerminators: []string{`\g`, `\G`},
	CancelTerminator:   `\c`,
	CommandPrefixes:    []string{`\`},
}

// scanAll scans |input| fed in pieces of |pieceLen| bytes, or all at once when |pieceLen| is 0.
func scanAll(t *testing.T, cfg ScannerConfig, input string, pieceLen int) []Statement {
	t.Helper()
	s := NewStatementScanner(cfg)
	if pieceLen == 0 {
		pieceLen = len(input) + 1
	}
	for i := 0; i < len(input); i += pieceLen {
		end := i + pieceLen
		if end > len(input) {
			end = len(input)
		}
		require.NoError(t, s.Feed([]byte(input[i:end])))
	}
	require.NoError(t, s.Close())
	var got []Statement
	for st, ok := s.Next(); ok; st, ok = s.Next() {
		got = append(got, st)
	}
	return got
}

func texts(statements []Statement) []string {
	var got []string
	for _, st := range statements {
		got = append(got, st.Text)
	}
	return got
}

func TestStatementScannerSplits(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected []string
	}{
		{name: "single", input: "select 1;", expected: []string{"select 1"}},
		{name: "no terminator at end of input", input: "select 1", expected: []string{"select 1"}},
		{name: "several on one line", input: "select null; select null;", expected: []string{"select null", "select null"}},
		{name: "several lines", input: "select 1;\nselect 2;\n", expected: []string{"select 1", "select 2"}},
		{name: "statement across lines", input: "select\n1\n;", expected: []string{"select\n1\n"}},
		{name: "empty statements", input: ";  ;", expected: []string{"", ""}},
		{name: "whitespace only", input: " \n\t\n", expected: nil},
		{name: "delimiter in single quotes", input: "select ';';", expected: []string{"select ';'"}},
		{name: "delimiter in double quotes", input: `select ";";`, expected: []string{`select ";"`}},
		{name: "delimiter in backticks", input: "select 1 as `;`;", expected: []string{"select 1 as `;`"}},
		{name: "doubled quote", input: "select 'it''s;';", expected: []string{"select 'it''s;'"}},
		{name: "doubled backtick", input: "select 1 as `a``;`;", expected: []string{"select 1 as `a``;`"}},
		{name: "escaped quote", input: `select 'a\';';`, expected: []string{`select 'a\';'`}},
		{name: "escaped backslash", input: `select 'a\\'; select 2;`, expected: []string{`select 'a\\'`, "select 2"}},
		{name: "backslash in backticks is not an escape", input: "select `a\\`; select 2;", expected: []string{"select `a\\`", "select 2"}},
		{name: "multi-line string", input: "insert into t values ('a\n;b\n');", expected: []string{"insert into t values ('a\n;b\n')"}},
		{name: "block comment", input: "select /* ; */ 1;", expected: []string{"select /* ; */ 1"}},
		{name: "block comment across lines", input: "select /* ;\n; */ 1;", expected: []string{"select /* ;\n; */ 1"}},
		{name: "slash star slash does not close", input: "select /*/ ; */ 1;", expected: []string{"select /*/ ; */ 1"}},
		{name: "executable comment", input: "/*!40101 SET x=1 */;", expected: []string{"/*!40101 SET x=1 */"}},
		{name: "double dash comment", input: "select 1 -- ;\n;", expected: []string{"select 1 -- ;\n"}},
		{name: "double dash at end of line", input: "select 1 --\n;", expected: []string{"select 1 --\n"}},
		{name: "double dash without space is not a comment", input: "select 1--1;\nselect 9;", expected: []string{"select 1--1", "select 9"}},
		{name: "hash comment", input: "select 1 # don't\n;", expected: []string{"select 1 # don't\n"}},
		{name: "hash in string", input: "select '#';", expected: []string{"select '#'"}},
		{name: "quote in comment", input: "select 1 /* ' */;", expected: []string{"select 1 /* ' */"}},
		{name: "comment lines before statement are dropped", input: "-- one\n# two\n/* three */\nselect 1;", expected: []string{"select 1"}},
		{name: "comment only", input: "-- one\n", expected: nil},
		{name: "comment before statement on same line", input: "/* a */ select 1;", expected: []string{"/* a */ select 1"}},
		{name: "unterminated quote at end of input", input: "select 'abc", expected: []string{"select 'abc"}},
		{name: "unterminated comment at end of input", input: "/* abc", expected: nil},
		{name: "delimiter command", input: "delimiter $$\nselect 1; select 2$$\nselect 3$$", expected: []string{"select 1; select 2", "select 3"}},
		{name: "delimiter command case", input: "DeLiMiTeR //\nselect 1//", expected: []string{"select 1"}},
		{name: "delimiter command after statement", input: "select 1; delimiter $$\nselect 2;$$", expected: []string{"select 1", "select 2;"}},
		{name: "delimiter command and restore", input: "delimiter $$\nselect 1$$\ndelimiter ;\nselect 2;", expected: []string{"select 1", "select 2"}},
		{name: "delimiter in a statement is not a command", input: "select delimiter from t;", expected: []string{"select delimiter from t"}},
		{name: "delimiter without argument is a statement", input: "delimiter\n;", expected: []string{"delimiter\n"}},
		{name: "long delimiter", input: "delimiter ;;;\nselect ';;;'; select 2;;;", expected: []string{"select ';;;'; select 2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, texts(scanAll(t, ScannerConfig{}, tt.input, 0)))
			for _, pieceLen := range []int{1, 2, 3, 7} {
				assert.Equal(t, tt.expected, texts(scanAll(t, ScannerConfig{}, tt.input, pieceLen)), "piece length %d", pieceLen)
			}
		})
	}
}

func TestStatementScannerTerminators(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected []Statement
	}{
		{
			name:     "delimiter",
			input:    "select 1;",
			expected: []Statement{{Text: "select 1", Terminator: ";", Line: 1}},
		},
		{
			name:  "special terminators",
			input: "select 1\\G select 2 \\g\nselect 3;",
			expected: []Statement{
				{Text: "select 1", Terminator: `\G`, Line: 1},
				{Text: "select 2 ", Terminator: `\g`, Line: 1},
				{Text: "select 3", Terminator: ";", Line: 2},
			},
		},
		{
			name:     "special terminator in quotes",
			input:    `select '\G';`,
			expected: []Statement{{Text: `select '\G'`, Terminator: ";", Line: 1}},
		},
		{
			name:     "special terminator in comment",
			input:    "select 1 /* \\G */;",
			expected: []Statement{{Text: "select 1 /* \\G */", Terminator: ";", Line: 1}},
		},
		{
			name:     "cancel discards the statement",
			input:    "select 1\n\\c\nselect 2;",
			expected: []Statement{{Text: "select 2", Terminator: ";", Line: 3}},
		},
		{
			name:  "cancel keeps earlier statements",
			input: "select 1; select 2 \\c select 3;",
			expected: []Statement{
				{Text: "select 1", Terminator: ";", Line: 1},
				{Text: "select 3", Terminator: ";", Line: 1},
			},
		},
		{
			name:     "cancel in quotes",
			input:    `select '\c';`,
			expected: []Statement{{Text: `select '\c'`, Terminator: ";", Line: 1}},
		},
		{
			name:     "special terminator alone",
			input:    "\\G\n",
			expected: []Statement{{Text: "", Terminator: `\G`, Line: 1}},
		},
		{
			name:     "cancel alone",
			input:    "\\c\n",
			expected: nil,
		},
		{
			name:  "line commands",
			input: "\\status\n  \\log -n 1;\n\\checkout -b x\n",
			expected: []Statement{
				{Text: `\status`, Line: 1, IsCommand: true},
				{Text: `\log -n 1`, Terminator: ";", Line: 2, IsCommand: true},
				{Text: `\checkout -b x`, Line: 3, IsCommand: true},
			},
		},
		{
			name:  "line command after statement",
			input: "select 1; \\status\nselect 2;",
			expected: []Statement{
				{Text: "select 1", Terminator: ";", Line: 1},
				{Text: `\status`, Line: 1, IsCommand: true},
				{Text: "select 2", Terminator: ";", Line: 2},
			},
		},
		{
			name:  "line command quotes",
			input: "\\commit -m \"a;b\"\nselect 1;",
			expected: []Statement{
				{Text: `\commit -m "a;b"`, Line: 1, IsCommand: true},
				{Text: "select 1", Terminator: ";", Line: 2},
			},
		},
		{
			name:  "unclosed quote ends with line command",
			input: "\\commit -m \"a\nselect 1;",
			expected: []Statement{
				{Text: `\commit -m "a`, Line: 1, IsCommand: true},
				{Text: "select 1", Terminator: ";", Line: 2},
			},
		},
		{
			name:     "backslash inside a statement is not a line command",
			input:    "select 1 \\merge\n;",
			expected: []Statement{{Text: "select 1 \\merge\n", Terminator: ";", Line: 1}},
		},
		{
			name:     "line command at end of input",
			input:    "\\status",
			expected: []Statement{{Text: `\status`, Line: 1, IsCommand: true}},
		},
		{
			name:  "lines skip comments and blank lines",
			input: "\n\n-- x\nselect\n1;\n\n  select 2;",
			expected: []Statement{
				{Text: "select\n1", Terminator: ";", Line: 4},
				{Text: "select 2", Terminator: ";", Line: 7},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, scanAll(t, shellScannerConfig, tt.input, 0))
			for _, pieceLen := range []int{1, 2, 5} {
				assert.Equal(t, tt.expected, scanAll(t, shellScannerConfig, tt.input, pieceLen), "piece length %d", pieceLen)
			}
		})
	}
}

func TestStatementScannerPending(t *testing.T) {
	tests := []struct {
		name    string
		lines   []string
		pending bool
	}{
		{name: "empty line", lines: []string{""}, pending: false},
		{name: "terminated", lines: []string{"select 1;"}, pending: false},
		{name: "unterminated", lines: []string{"select 1"}, pending: true},
		{name: "terminated then unterminated", lines: []string{"select 1; select 2"}, pending: true},
		{name: "open quote", lines: []string{"select ';"}, pending: true},
		{name: "open double quote", lines: []string{`select ";`}, pending: true},
		{name: "open backtick", lines: []string{"select `;"}, pending: true},
		{name: "quote closed on next line", lines: []string{"select ';", "';"}, pending: false},
		{name: "open block comment", lines: []string{"select /* ;"}, pending: true},
		{name: "open block comment alone", lines: []string{"/* abc"}, pending: true},
		{name: "closed block comment alone", lines: []string{"/* abc */"}, pending: false},
		{name: "line comment after statement", lines: []string{"select -- ;"}, pending: true},
		{name: "line comment alone", lines: []string{"-- select 1"}, pending: false},
		{name: "hash comment with quote", lines: []string{"select 1 # don't", ";"}, pending: false},
		{name: "trailing comment after terminator", lines: []string{"select 1; -- done"}, pending: false},
		{name: "line command", lines: []string{"\\status"}, pending: false},
		{name: "cancel", lines: []string{"select 1", "\\c"}, pending: false},
		{name: "special terminator", lines: []string{"select 1", "\\G"}, pending: false},
		{name: "delimiter command", lines: []string{"delimiter $$"}, pending: false},
		{name: "statement after delimiter change", lines: []string{"delimiter $$", "select 1;"}, pending: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := NewStatementScanner(shellScannerConfig)
			for _, line := range tt.lines {
				require.NoError(t, s.Feed([]byte(line+"\n")))
			}
			assert.Equal(t, tt.pending, s.Pending())
		})
	}
}

func TestStatementScannerTakeEnding(t *testing.T) {
	s := NewStatementScanner(shellScannerConfig)
	require.NoError(t, s.Feed([]byte("\n-- comment\n")))
	_, ended := s.TakeEnding()
	assert.False(t, ended)

	require.NoError(t, s.Feed([]byte("select 1; select 2\\G\n")))
	terminator, ended := s.TakeEnding()
	assert.True(t, ended)
	assert.Equal(t, `\G`, terminator)
	_, ended = s.TakeEnding()
	assert.False(t, ended)

	require.NoError(t, s.Feed([]byte("select 3\n\\c\n")))
	terminator, ended = s.TakeEnding()
	assert.True(t, ended)
	assert.Equal(t, `\c`, terminator)

	require.NoError(t, s.Feed([]byte("delimiter $$\n")))
	terminator, ended = s.TakeEnding()
	assert.True(t, ended)
	assert.Equal(t, "", terminator)
	assert.Equal(t, "$$", s.Delimiter())
}

func TestStatementScannerReset(t *testing.T) {
	s := NewStatementScanner(shellScannerConfig)
	require.NoError(t, s.Feed([]byte("delimiter $$\nselect 1$$ select 'abc\n")))
	require.True(t, s.Pending())
	s.Reset()
	assert.False(t, s.Pending())
	_, ok := s.Next()
	assert.False(t, ok)
	_, ended := s.TakeEnding()
	assert.False(t, ended)

	require.NoError(t, s.Feed([]byte("select 2$$\n")))
	st, ok := s.Next()
	require.True(t, ok)
	assert.Equal(t, "select 2", st.Text)
	assert.Equal(t, "$$", st.Terminator)
}

func TestStatementScannerMaxSize(t *testing.T) {
	s := NewStatementScanner(ScannerConfig{MaxStatementBytes: 10})
	require.NoError(t, s.Feed([]byte("select 1; select 2;")))
	assert.Equal(t, ErrStatementTooLarge, s.Feed([]byte("select 123456789")))
}

func TestReaderScanner(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 20000; i++ {
		sb.WriteString("insert into t values (1, 'a;b');\n")
	}
	sb.WriteString("select 'last'")
	r := NewReaderScanner(strings.NewReader(sb.String()), ScannerConfig{})
	count := 0
	var last Statement
	for r.Scan() {
		count++
		last = r.Statement()
		if count == 1 {
			assert.Equal(t, "insert into t values (1, 'a;b')", r.Text())
		}
	}
	require.NoError(t, r.Err())
	assert.Equal(t, 20001, count)
	assert.Equal(t, Statement{Text: "select 'last'", Line: 20001}, last)
}

func TestReaderScannerLargeStatement(t *testing.T) {
	value := strings.Repeat("x;", 300000)
	input := "select 1;\ninsert into t values ('" + value + "');\nselect 2;"
	r := NewReaderScanner(strings.NewReader(input), ScannerConfig{})
	var got []string
	for r.Scan() {
		got = append(got, r.Text())
	}
	require.NoError(t, r.Err())
	assert.Equal(t, []string{"select 1", "insert into t values ('" + value + "')", "select 2"}, got)
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) {
	return 0, io.ErrUnexpectedEOF
}

func TestReaderScannerError(t *testing.T) {
	r := NewReaderScanner(failingReader{}, ScannerConfig{})
	assert.False(t, r.Scan())
	assert.Equal(t, io.ErrUnexpectedEOF, r.Err())
}
