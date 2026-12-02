// +build windows

package ishell

import (
	"github.com/dolthub/readline"
)

func clearScreen(s *Shell) error {
	return readline.ClearScreen(s.writer)
}
