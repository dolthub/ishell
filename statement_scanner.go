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
	"bytes"
	"errors"
	"io"
)

// DefaultMaxStatementBytes is the largest statement a StatementScanner accepts by default.
const DefaultMaxStatementBytes = 100*1024*1024 + 4096

const readChunkBytes = 64 * 1024

// ErrStatementTooLarge is returned when a statement exceeds the scanner's maximum size.
var ErrStatementTooLarge = errors.New("exceeded max query size")

var delimiterKeyword = []byte("delimiter")

// ScannerConfig configures a StatementScanner.
type ScannerConfig struct {
	// Delimiter ends a statement. It defaults to ";". A DELIMITER command that starts a statement changes it.
	Delimiter string
	// SpecialTerminators end a statement like the delimiter, e.g. \g and \G.
	SpecialTerminators []string
	// CancelTerminator discards the statement it ends, e.g. \c.
	CancelTerminator string
	// CommandPrefixes start a line command when one of them begins a statement. A line command ends at the end of
	// its line or at the delimiter.
	CommandPrefixes []string
	// MaxStatementBytes defaults to DefaultMaxStatementBytes.
	MaxStatementBytes int
}

// Statement is a statement or line command found by a StatementScanner.
type Statement struct {
	// Text omits leading whitespace and the terminator. Comment lines before the statement are dropped.
	Text string
	// Terminator is the delimiter or special terminator that ended the statement. It is empty for a statement
	// ended by the end of input and for a line command ended by the end of its line.
	Terminator string
	// Line is the 1-based input line on which Text starts.
	Line      int
	IsCommand bool
}

// StatementScanner splits SQL input into statements the way the mysql client does. It is fed input in pieces of
// any size, never reads ahead, and keeps its state between pieces, so it serves both an interactive shell fed one
// line at a time and a batch reader. Quotes, backslash escapes, and comments are honored when looking for
// terminators.
type StatementScanner struct {
	delimiter []byte
	specials  [][]byte
	cancel    []byte
	prefixes  [][]byte
	maxBytes  int

	buf       []byte
	pos       int
	start     int
	line      int
	startLine int
	atEOF     bool
	err       error

	quote        byte
	escaped      bool
	blockComment bool
	lineComment  bool
	inCommand    bool
	hasContent   bool

	ready     []Statement
	ended     bool
	endedWith string
}

// NewStatementScanner returns a scanner configured by |cfg|.
func NewStatementScanner(cfg ScannerConfig) *StatementScanner {
	s := &StatementScanner{line: 1, startLine: 1, maxBytes: cfg.MaxStatementBytes}
	if s.maxBytes <= 0 {
		s.maxBytes = DefaultMaxStatementBytes
	}
	s.SetDelimiter(cfg.Delimiter)
	for _, t := range cfg.SpecialTerminators {
		if t != "" {
			s.specials = append(s.specials, []byte(t))
		}
	}
	if cfg.CancelTerminator != "" {
		s.cancel = []byte(cfg.CancelTerminator)
	}
	for _, p := range cfg.CommandPrefixes {
		if p != "" {
			s.prefixes = append(s.prefixes, []byte(p))
		}
	}
	return s
}

// Delimiter returns the current statement delimiter.
func (s *StatementScanner) Delimiter() string {
	return string(s.delimiter)
}

// SetDelimiter sets the statement delimiter, or restores ";" when |delimiter| is empty.
func (s *StatementScanner) SetDelimiter(delimiter string) {
	if delimiter == "" {
		delimiter = ";"
	}
	s.delimiter = []byte(delimiter)
}

// Feed scans |p| as the next piece of input.
func (s *StatementScanner) Feed(p []byte) error {
	if s.err != nil {
		return s.err
	}
	if s.atEOF {
		return errors.New("statement scanner fed after Close")
	}
	s.compact()
	s.buf = append(s.buf, p...)
	return s.scan()
}

// Close marks the end of input. A statement left unterminated is returned by Next if it has content.
func (s *StatementScanner) Close() error {
	if s.err != nil || s.atEOF {
		return s.err
	}
	s.atEOF = true
	if err := s.scan(); err != nil {
		return err
	}
	if s.hasContent {
		s.emit(len(s.buf), "")
	}
	s.resetStatement(len(s.buf))
	return nil
}

// Next returns the next complete statement, if there is one.
func (s *StatementScanner) Next() (Statement, bool) {
	if len(s.ready) == 0 {
		return Statement{}, false
	}
	st := s.ready[0]
	s.ready[0] = Statement{}
	s.ready = s.ready[1:]
	return st, true
}

// Pending reports whether scanned input has started a statement that no terminator has ended yet: an open quote or
// block comment, a line command, or statement text. Whitespace and finished comments are not pending.
func (s *StatementScanner) Pending() bool {
	return s.hasContent || s.quote != 0 || s.blockComment || s.inCommand || s.pos < len(s.buf)
}

// TakeEnding reports whether a statement, line command, cancellation or DELIMITER command ended since the last call,
// and the terminator of the last one. It then forgets them.
func (s *StatementScanner) TakeEnding() (terminator string, ended bool) {
	terminator, ended = s.endedWith, s.ended
	s.endedWith, s.ended = "", false
	return terminator, ended
}

// Reset discards all input not yet returned by Next, and the statements Next has yet to return. The delimiter and
// the line count are kept.
func (s *StatementScanner) Reset() {
	s.buf = s.buf[:0]
	s.ready = nil
	s.err = nil
	s.atEOF = false
	s.ended, s.endedWith = false, ""
	s.resetStatement(0)
}

func (s *StatementScanner) compact() {
	if s.start == 0 || s.start < len(s.buf)/2 {
		return
	}
	n := copy(s.buf, s.buf[s.start:])
	s.buf = s.buf[:n]
	s.pos -= s.start
	s.start = 0
}

func (s *StatementScanner) resetStatement(at int) {
	s.pos = at
	s.start = at
	s.startLine = s.line
	s.quote = 0
	s.escaped = false
	s.blockComment = false
	s.lineComment = false
	s.inCommand = false
	s.hasContent = false
}

func (s *StatementScanner) emit(end int, terminator string) {
	s.ready = append(s.ready, Statement{
		Text:       string(s.buf[s.start:end]),
		Terminator: terminator,
		Line:       s.startLine,
		IsCommand:  s.inCommand,
	})
	s.ended, s.endedWith = true, terminator
}

func (s *StatementScanner) scan() error {
	for s.pos < len(s.buf) {
		if s.pos-s.start > s.maxBytes {
			s.err = ErrStatementTooLarge
			return s.err
		}
		if !s.step() {
			break
		}
	}
	return nil
}

// advance moves past |n| bytes, counting lines.
func (s *StatementScanner) advance(n int) {
	s.line += bytes.Count(s.buf[s.pos:s.pos+n], []byte{'\n'})
	s.pos += n
}

// step scans the input at |pos|. It returns false when it needs more input to decide.
func (s *StatementScanner) step() bool {
	b := s.buf[s.pos]
	switch {
	case s.inCommand && b == '\n':
		s.emit(s.pos, "")
		s.resetStatement(s.pos)
		return true
	case s.lineComment:
		if b == '\n' {
			s.lineComment = false
			return s.stepCode()
		}
		s.advance(1)
		return true
	case s.blockComment:
		if b == '*' {
			if s.pos+1 >= len(s.buf) {
				return s.atEOF && s.skipByte()
			}
			if s.buf[s.pos+1] == '/' {
				s.blockComment = false
				s.advance(2)
				return true
			}
		}
		s.advance(1)
		return true
	case s.quote != 0:
		switch {
		case s.escaped:
			s.escaped = false
		case b == '\\' && s.quote != '`':
			s.escaped = true
		case b == s.quote:
			s.quote = 0
		}
		s.advance(1)
		return true
	default:
		return s.stepCode()
	}
}

func (s *StatementScanner) skipByte() bool {
	s.advance(1)
	return true
}

// stepCode scans the input at |pos|, which is outside quotes and comments.
func (s *StatementScanner) stepCode() bool {
	b := s.buf[s.pos]
	if !s.hasContent && !s.inCommand {
		if isSQLSpace(b) {
			isNewline := b == '\n'
			s.advance(1)
			if isNewline || s.start == s.pos-1 {
				// Whitespace and comment lines before a statement are not part of it.
				s.start = s.pos
				s.startLine = s.line
			}
			return true
		}
		if done, ok := s.stepStatementStart(); !ok || done {
			return ok
		}
	}

	if m, ok := s.matchAt(s.delimiter); !ok {
		return false
	} else if m {
		s.emit(s.pos, string(s.delimiter))
		s.advance(len(s.delimiter))
		s.resetStatement(s.pos)
		return true
	}
	if s.inCommand {
		if b == '\'' || b == '"' {
			s.quote = b
		}
		return s.skipByte()
	}
	if s.cancel != nil {
		if m, ok := s.matchAt(s.cancel); !ok {
			return false
		} else if m {
			s.advance(len(s.cancel))
			s.resetStatement(s.pos)
			s.ended, s.endedWith = true, string(s.cancel)
			return true
		}
	}
	for _, special := range s.specials {
		if m, ok := s.matchAt(special); !ok {
			return false
		} else if m {
			s.emit(s.pos, string(special))
			s.advance(len(special))
			s.resetStatement(s.pos)
			return true
		}
	}

	switch b {
	case '\'', '"', '`':
		s.quote = b
		s.hasContent = true
	case '#':
		s.lineComment = true
	case '-':
		// "--" starts a comment only when followed by whitespace or the end of input.
		if s.pos+2 >= len(s.buf) && !s.atEOF {
			return false
		}
		if s.pos+1 < len(s.buf) && s.buf[s.pos+1] == '-' && (s.pos+2 >= len(s.buf) || isSQLSpace(s.buf[s.pos+2])) {
			s.lineComment = true
			s.advance(2)
			return true
		}
		s.hasContent = true
	case '/':
		if s.pos+2 >= len(s.buf) && !s.atEOF {
			return false
		}
		if s.pos+1 < len(s.buf) && s.buf[s.pos+1] == '*' {
			// "/*!" and "/*+" comments hold statement text.
			if s.pos+2 < len(s.buf) && (s.buf[s.pos+2] == '!' || s.buf[s.pos+2] == '+') {
				s.hasContent = true
			}
			s.blockComment = true
			s.advance(2)
			return true
		}
		s.hasContent = true
	default:
		if !isSQLSpace(b) {
			s.hasContent = true
		}
	}
	return s.skipByte()
}

// stepStatementStart recognizes what may only begin a statement: a DELIMITER command, a terminator on its own, and
// a line command. |done| reports that it consumed input; |ok| is false when it needs more input to decide.
func (s *StatementScanner) stepStatementStart() (done bool, ok bool) {
	if done, ok = s.stepDelimiterCommand(); !ok || done {
		return done, ok
	}
	for _, prefix := range s.prefixes {
		m, ok := s.matchAt(prefix)
		if !ok {
			return false, false
		}
		if !m {
			continue
		}
		// A terminator that looks like a line command, such as \c, ends a statement when it stands alone.
		if s.cancel != nil {
			if m, ok := s.matchWordAt(s.cancel); !ok || m {
				return false, ok
			}
		}
		for _, special := range s.specials {
			if m, ok := s.matchWordAt(special); !ok || m {
				return false, ok
			}
		}
		s.inCommand = true
		s.hasContent = true
		s.advance(len(prefix))
		return true, true
	}
	return false, true
}

// stepDelimiterCommand handles a "DELIMITER <delimiter>" command, which ends at the end of its line.
func (s *StatementScanner) stepDelimiterCommand() (done bool, ok bool) {
	rest := s.buf[s.pos:]
	n := len(delimiterKeyword)
	if len(rest) <= n {
		if !s.atEOF && bytes.EqualFold(rest, delimiterKeyword[:len(rest)]) {
			return false, false
		}
		return false, true
	}
	if !bytes.EqualFold(rest[:n], delimiterKeyword) || (rest[n] != ' ' && rest[n] != '\t') {
		return false, true
	}
	lineEnd := bytes.IndexByte(rest, '\n')
	if lineEnd < 0 {
		if !s.atEOF {
			return false, false
		}
		lineEnd = len(rest)
	}
	fields := bytes.Fields(rest[n:lineEnd])
	if len(fields) == 0 {
		return false, true
	}
	s.delimiter = append([]byte(nil), fields[0]...)
	s.advance(lineEnd)
	s.resetStatement(s.pos)
	s.ended, s.endedWith = true, ""
	return true, true
}

// matchAt reports whether |token| is at |pos|. |ok| is false when it needs more input to decide.
func (s *StatementScanner) matchAt(token []byte) (matched bool, ok bool) {
	rest := s.buf[s.pos:]
	if len(rest) < len(token) {
		return false, s.atEOF || !bytes.HasPrefix(token, rest)
	}
	return bytes.HasPrefix(rest, token), true
}

// matchWordAt is matchAt for a |token| that must not be followed by a letter, digit or underscore.
func (s *StatementScanner) matchWordAt(token []byte) (matched bool, ok bool) {
	if m, ok := s.matchAt(token); !m || !ok {
		return m, ok
	}
	next := s.pos + len(token)
	if next == len(s.buf) {
		return s.atEOF, s.atEOF
	}
	return !isWordByte(s.buf[next]), true
}

func isSQLSpace(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return true
	}
	return false
}

func isWordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// ReaderScanner reads statements from an io.Reader with a StatementScanner.
type ReaderScanner struct {
	r       io.Reader
	scanner *StatementScanner
	chunk   []byte
	stmt    Statement
	err     error
	done    bool
}

// NewReaderScanner returns a ReaderScanner for |r| configured by |cfg|.
func NewReaderScanner(r io.Reader, cfg ScannerConfig) *ReaderScanner {
	return &ReaderScanner{r: r, scanner: NewStatementScanner(cfg), chunk: make([]byte, readChunkBytes)}
}

// Scan advances to the next statement, returning false at the end of input or on an error.
func (r *ReaderScanner) Scan() bool {
	for {
		if st, ok := r.scanner.Next(); ok {
			r.stmt = st
			return true
		}
		if r.done || r.err != nil {
			return false
		}
		n, err := r.r.Read(r.chunk)
		if n > 0 {
			if ferr := r.scanner.Feed(r.chunk[:n]); ferr != nil {
				r.err = ferr
			}
		}
		if err == io.EOF {
			r.done = true
			if cerr := r.scanner.Close(); cerr != nil && r.err == nil {
				r.err = cerr
			}
		} else if err != nil && r.err == nil {
			r.err = err
		}
	}
}

// Statement returns the statement found by the last call to Scan.
func (r *ReaderScanner) Statement() Statement {
	return r.stmt
}

// Text returns the text of the statement found by the last call to Scan.
func (r *ReaderScanner) Text() string {
	return r.stmt.Text
}

// Err returns the first error other than io.EOF that stopped Scan.
func (r *ReaderScanner) Err() error {
	return r.err
}

// Line returns the line on which the statement being scanned starts.
func (r *ReaderScanner) Line() int {
	return r.scanner.startLine
}
