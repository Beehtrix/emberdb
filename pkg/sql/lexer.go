package sql

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Tokenize cuts src into tokens. On success the last token is TokEOF, placed
// just past the end of the text.
func Tokenize(src string) ([]Token, error) {
	l := &lexer{src: src, line: 1, col: 1}
	var toks []Token
	for {
		tok, err := l.next()
		if err != nil {
			return nil, err
		}
		toks = append(toks, tok)
		if tok.Kind == TokEOF {
			return toks, nil
		}
	}
}

// lexer walks the text one character at a time and keeps track of the line
// and column of the next character.
type lexer struct {
	src       string
	pos       int // byte offset of the next character
	line, col int
}

// peek returns the next character without moving past it, or 0 at the end.
func (l *lexer) peek() rune {
	if l.pos >= len(l.src) {
		return 0
	}
	r, _ := utf8.DecodeRuneInString(l.src[l.pos:])
	return r
}

// advance moves past the next character.
func (l *lexer) advance() {
	r, size := utf8.DecodeRuneInString(l.src[l.pos:])
	l.pos += size
	if r == '\n' {
		l.line++
		l.col = 1
	} else {
		l.col++
	}
}

func (l *lexer) startsWith(s string) bool { return strings.HasPrefix(l.src[l.pos:], s) }

// take moves past characters while ok accepts them and returns them.
func (l *lexer) take(ok func(rune) bool) string {
	start := l.pos
	for l.pos < len(l.src) && ok(l.peek()) {
		l.advance()
	}
	return l.src[start:l.pos]
}

func errorAt(line, col int, format string, args ...interface{}) error {
	return &Error{Line: line, Col: col, Msg: fmt.Sprintf(format, args...)}
}

func (l *lexer) next() (Token, error) {
	if err := l.skipSpaceAndComments(); err != nil {
		return Token{}, err
	}
	line, col := l.line, l.col
	token := func(kind TokenKind, text string) (Token, error) {
		return Token{Kind: kind, Text: text, Line: line, Col: col}, nil
	}
	if l.pos >= len(l.src) {
		return token(TokEOF, "")
	}
	switch r := l.peek(); {
	case isLetter(r):
		word := l.take(isWordChar)
		if upper := strings.ToUpper(word); keywords[upper] {
			return token(TokKeyword, upper)
		}
		return token(TokIdent, strings.ToLower(word))
	case isDigit(r):
		digits := l.take(isDigit)
		if isWordChar(l.peek()) {
			return Token{}, errorAt(line, col, "invalid number")
		}
		if _, err := strconv.ParseInt(digits, 10, 64); err != nil {
			return Token{}, errorAt(line, col, "integer out of range")
		}
		return token(TokInt, digits)
	case r == '\'':
		s, ok := l.quoted('\'')
		if !ok {
			return Token{}, errorAt(line, col, "unterminated string")
		}
		return token(TokString, s)
	case r == '"':
		s, ok := l.quoted('"')
		if !ok {
			return Token{}, errorAt(line, col, "unterminated quoted name")
		}
		if s == "" {
			return Token{}, errorAt(line, col, "empty quoted name")
		}
		return Token{Kind: TokIdent, Text: s, Line: line, Col: col, Quoted: true}, nil
	case r == '?':
		l.advance()
		return token(TokParam, "?")
	}
	for _, op := range operators {
		if l.startsWith(op) {
			for range op {
				l.advance()
			}
			return token(TokOp, op)
		}
	}
	return Token{}, errorAt(line, col, "unexpected character %q", l.peek())
}

// quoted reads a string or a quoted name that starts at the next character,
// which is the quote q. Inside, a doubled quote stands for one quote. The
// bytes in between are kept exactly as they are.
func (l *lexer) quoted(q rune) (string, bool) {
	l.advance()
	var b strings.Builder
	start := l.pos
	for l.pos < len(l.src) {
		if l.peek() != q {
			l.advance()
			continue
		}
		b.WriteString(l.src[start:l.pos])
		l.advance()
		if l.peek() != q {
			return b.String(), true
		}
		start = l.pos // the second quote of a pair starts the next run
		l.advance()
	}
	return "", false
}

// skipSpaceAndComments moves past white space, "--" comments that run to the
// end of the line, and "/* */" comments.
func (l *lexer) skipSpaceAndComments() error {
	for l.pos < len(l.src) {
		switch {
		case strings.ContainsRune(" \t\n\r\f\v", l.peek()):
			l.advance()
		case l.startsWith("--"):
			for l.pos < len(l.src) && l.peek() != '\n' {
				l.advance()
			}
		case l.startsWith("/*"):
			line, col := l.line, l.col
			l.advance()
			l.advance()
			for !l.startsWith("*/") {
				if l.pos >= len(l.src) {
					return errorAt(line, col, "unterminated comment")
				}
				l.advance()
			}
			l.advance()
			l.advance()
		default:
			return nil
		}
	}
	return nil
}

func isLetter(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' }

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

func isWordChar(r rune) bool { return isLetter(r) || isDigit(r) }
