package ishell

import (
	"io"
	"strings"
	"testing"

	"github.com/dolthub/readline"
	"github.com/stretchr/testify/require"
)

func TestAnyBackslashCommand(t *testing.T) {
	// https://github.com/dolthub/dolt/issues/12065
	// Each input is a stream of lines fed to stdin across one or more prompts;
	// expected lists the separate entries dispatched to the Uninterpreted handler.
	tests := []struct {
		name     string
		input    string
		expected []string
	}{
		{
			name:     "unknown command on first line",
			input:    "\\tables\nselect 1;\n",
			expected: []string{"\\tables", "select 1;"},
		},
		{
			name:     "command with leading whitespace",
			input:    "  \\tables\nselect 1;\n",
			expected: []string{"  \\tables", "select 1;"},
		},
		{
			name:     "command after blank line",
			input:    "\n\\tables\nselect 1;\n",
			expected: []string{"\n\\tables", "select 1;"},
		},
		{
			name:     "mid-line backslash is not a command",
			input:    "select 1 \\merge\n;\n",
			expected: []string{"select 1 \\merge\n;"},
		},
		{
			name:     "mid-statement backslash line is not a command",
			input:    "select 'first\n\\second\nthird';\n",
			expected: []string{"select 'first\n\\second\nthird';"},
		},
		{
			name:     "special terminator still ends multiline query",
			input:    "select 1\n\\c\nselect 2;\n",
			expected: []string{"select 1\n\\c", "select 2;"},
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
				LineTerminator:      ";",
				SpecialTerminators:  []string{"\\g", "\\G", "\\c"},
				AnyBackslashCommand: true,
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
