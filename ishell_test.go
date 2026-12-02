package ishell

import (
	"io"
	"strings"
	"testing"

	"github.com/dolthub/readline"
	"github.com/stretchr/testify/require"
)

func TestBackslashCommandIndex(t *testing.T) {
	// https://github.com/dolthub/dolt/issues/12065
	tests := []struct {
		name     string
		input    string
		index    func(input, line string) int
		expected []string
	}{
		{
			name:     "standalone command on first line",
			input:    "\\unknown\nselect 1;\n",
			index:    func(_, line string) int { return strings.IndexByte(line, '\\') },
			expected: []string{"\\unknown", "select 1;"},
		},
		{
			name:     "mid-statement command keeps buffered sql",
			input:    "select 1\n\\ls\n;\n",
			index:    func(_, line string) int { return strings.IndexByte(line, '\\') },
			expected: []string{"\\ls", "select 1\n;"},
		},
		{
			name:     "mid-line command before terminator",
			input:    "select 1 \\ls\n;\n",
			index:    func(_, line string) int { return strings.IndexByte(line, '\\') },
			expected: []string{"\\ls", "select 1 \n;"},
		},
		{
			name:     "command after terminator runs after statement",
			input:    "select 1; \\ls\n",
			index:    func(_, line string) int { return strings.IndexByte(line, '\\') },
			expected: []string{"select 1; ", "\\ls"},
		},
		{
			name:     "negative offset keeps backslash in statement",
			input:    "select '\\ls';\n",
			index:    func(_, _ string) int { return -1 },
			expected: []string{"select '\\ls';"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			shell := NewUninterpreted(&UninterpretedConfig{
				ReadlineConfig: &readline.Config{
					Stdin:  io.NopCloser(strings.NewReader(tt.input)),
					Stdout: io.Discard,
					Stderr: io.Discard,
				},
				LineTerminator:        ";",
				BackslashCommandIndex: tt.index,
			})
			shell.EOF(func(c *Context) { c.Stop() })
			shell.Uninterpreted(func(c *Context) {
				if strings.TrimSpace(c.Args[0]) != "" {
					got = append(got, c.Args[0])
				}
			})
			shell.Run()
			require.Equal(t, tt.expected, got)
		})
	}
}
