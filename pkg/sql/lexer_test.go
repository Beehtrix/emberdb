package sql

import (
	"fmt"
	"strings"
	"testing"
)

// render writes tokens as KIND:text, with @line:col when positions is set.
func render(toks []Token, positions bool) string {
	var parts []string
	for _, t := range toks {
		s := fmt.Sprintf("%v:%s", t.Kind, t.Text)
		if positions {
			s += fmt.Sprintf("@%d:%d", t.Line, t.Col)
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

func lex(t *testing.T, src string, positions bool) string {
	t.Helper()
	toks, err := Tokenize(src)
	if err != nil {
		t.Fatalf("Tokenize(%q): %v", src, err)
	}
	return render(toks, positions)
}

func TestLexKinds(t *testing.T) {
	got := lex(t, `select Name, "Order" from t where x >= 10 and s = 'it''s' -- c`, false)
	want := "KEYWORD:SELECT IDENT:name OP:, IDENT:Order KEYWORD:FROM IDENT:t KEYWORD:WHERE " +
		"IDENT:x OP:>= INT:10 KEYWORD:AND IDENT:s OP:= STRING:it's EOF:"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestLexOperators(t *testing.T) {
	got := lex(t, "( ) , ; * = != <> < <= > >= + - / % ?", false)
	want := "OP:( OP:) OP:, OP:; OP:* OP:= OP:!= OP:<> OP:< OP:<= OP:> OP:>= OP:+ OP:- OP:/ OP:% PARAM:? EOF:"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestLexPositions(t *testing.T) {
	got := lex(t, "SELECT\n  a,\r\n b", true)
	want := "KEYWORD:SELECT@1:1 IDENT:a@2:3 OP:,@2:4 IDENT:b@3:2 EOF:@3:3"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestLexComments(t *testing.T) {
	got := lex(t, "SELECT -- note\n a /* x\ny */ , b", true)
	want := "KEYWORD:SELECT@1:1 IDENT:a@2:2 OP:,@3:6 IDENT:b@3:8 EOF:@3:9"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestLexUnicode(t *testing.T) {
	e, c := string(rune(0xe9)), string(rune(0xe7)) // e with an acute accent, c with a cedilla
	if got, want := lex(t, "SELECT 'caf"+e+"'", false), "KEYWORD:SELECT STRING:caf"+e+" EOF:"; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	_, err := Tokenize("SELECT " + c)
	if err == nil || err.Error() != "line 1, column 8: unexpected character '"+c+"'" {
		t.Fatalf("error = %v", err)
	}
}

// The dot and || are SQL tokens, so the lexer reads them. The parser joins
// strings with ||, and uses the dot to explain that qualified names and
// decimal numbers are not supported yet.
func TestLexDotAndConcat(t *testing.T) {
	if got, want := lex(t, "a.b || 1.5", false), "IDENT:a OP:. IDENT:b OP:|| INT:1 OP:. INT:5 EOF:"; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// The parser finds words such as LIKE by their text, so a token says whether
// its name was written in double quotes.
func TestLexQuotedNames(t *testing.T) {
	toks, err := Tokenize(`"like" like`)
	if err != nil {
		t.Fatal(err)
	}
	if toks[0].Text != "like" || !toks[0].Quoted || toks[1].Text != "like" || toks[1].Quoted {
		t.Fatalf("tokens = %+v", toks)
	}
}

func TestLexErrors(t *testing.T) {
	cases := []struct{ src, want string }{
		{"SELECT 'abc", "line 1, column 8: unterminated string"},
		{`SELECT "abc`, "line 1, column 8: unterminated quoted name"},
		{"SELECT /* x", "line 1, column 8: unterminated comment"},
		{`SELECT ""`, "line 1, column 8: empty quoted name"},
		{"SELECT 9223372036854775808", "line 1, column 8: integer out of range"},
		{"SELECT 12abc", "line 1, column 8: invalid number"},
		{"SELECT !", "line 1, column 8: unexpected character '!'"},
		{"SELECT @", "line 1, column 8: unexpected character '@'"},
		{"SELECT 1 | 2", "line 1, column 10: unexpected character '|'"},
		{"SELECT\n  'abc", "line 2, column 3: unterminated string"},
	}
	for _, c := range cases {
		_, err := Tokenize(c.src)
		if err == nil || err.Error() != c.want {
			t.Errorf("Tokenize(%q) error = %v, want %q", c.src, err, c.want)
		}
	}
}
