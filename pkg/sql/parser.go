package sql

import (
	"fmt"
	"strconv"
	"strings"
)

// maxDepth caps how deeply expressions may nest, so that no input can run
// the parser out of stack.
const maxDepth = 1000

// Parse parses a single statement. One semicolon may follow it.
func Parse(src string) (Stmt, error) {
	toks, err := Tokenize(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	s, err := p.statement()
	if err != nil {
		return nil, err
	}
	p.acceptOp(";")
	if t := p.peek(); t.Kind != TokEOF {
		return nil, p.errorAt(t, "expected end of statement, found %s", describe(t))
	}
	return s, nil
}

// parser builds statements from tokens by recursive descent: one method per
// grammar rule, each consuming the tokens of its rule.
type parser struct {
	toks   []Token
	pos    int
	params int // placeholders numbered so far in this statement
	depth  int // nesting of expressions being parsed
}

func (p *parser) peek() Token { return p.toks[p.pos] }

func (p *parser) next() Token {
	t := p.toks[p.pos]
	if t.Kind != TokEOF {
		p.pos++
	}
	return t
}

func (p *parser) isKeyword(kw string) bool {
	t := p.peek()
	return t.Kind == TokKeyword && t.Text == kw
}

func (p *parser) acceptKeyword(kw string) bool {
	if p.isKeyword(kw) {
		p.next()
		return true
	}
	return false
}

func (p *parser) expectKeyword(kw string) error {
	if !p.acceptKeyword(kw) {
		return p.unexpected(kw)
	}
	return nil
}

func (p *parser) isOp(op string) bool {
	t := p.peek()
	return t.Kind == TokOp && t.Text == op
}

func (p *parser) acceptOp(op string) bool {
	if p.isOp(op) {
		p.next()
		return true
	}
	return false
}

func (p *parser) expectOp(op string) error {
	if !p.acceptOp(op) {
		return p.unexpected(op)
	}
	return nil
}

func (p *parser) errorAt(t Token, format string, args ...interface{}) error {
	return &Error{Line: t.Line, Col: t.Col, Msg: fmt.Sprintf(format, args...)}
}

// unexpected reports that the next token is not the expected one.
func (p *parser) unexpected(expected string) error {
	t := p.peek()
	return p.errorAt(t, "expected %s, found %s", expected, describe(t))
}

// describe names a token for an error message.
func describe(t Token) string {
	switch t.Kind {
	case TokEOF:
		return "end of input"
	case TokKeyword:
		return "keyword " + t.Text
	case TokIdent:
		return QuoteIdent(t.Text)
	case TokString:
		return (&StrLit{Value: t.Text}).String()
	}
	return t.Text
}

// name reads an identifier. A keyword in its place gets a hint, since using
// a reserved word as a name is an easy mistake to make.
func (p *parser) name(what string) (string, error) {
	t := p.peek()
	if t.Kind == TokIdent {
		p.next()
		return t.Text, nil
	}
	if t.Kind == TokKeyword {
		return "", p.errorAt(t, "expected %s, found keyword %s (write %q to use it as a name)",
			what, t.Text, strings.ToLower(t.Text))
	}
	return "", p.unexpected(what)
}

func (p *parser) statement() (Stmt, error) {
	p.params = 0
	if p.isKeyword("SELECT") {
		return p.selectStmt()
	}
	return nil, p.unexpected("a statement")
}

func (p *parser) selectStmt() (Stmt, error) {
	p.next() // SELECT
	s := &Select{}
	var err error
	if p.acceptOp("*") {
		s.Star = true
		if p.isOp(",") {
			return nil, p.errorAt(p.peek(), "SELECT * cannot be combined with other result columns")
		}
	} else {
		for {
			item := SelectItem{}
			if item.Expr, err = p.expr(); err != nil {
				return nil, err
			}
			if p.acceptKeyword("AS") {
				if item.Alias, err = p.name("an alias"); err != nil {
					return nil, err
				}
			}
			s.Items = append(s.Items, item)
			if !p.acceptOp(",") {
				break
			}
		}
	}
	if p.acceptKeyword("FROM") {
		if s.From, err = p.name("a table name"); err != nil {
			return nil, err
		}
	}
	if s.Where, err = p.where(); err != nil {
		return nil, err
	}
	if p.acceptKeyword("ORDER") {
		if err := p.expectKeyword("BY"); err != nil {
			return nil, err
		}
		for {
			item := OrderItem{}
			if item.Expr, err = p.expr(); err != nil {
				return nil, err
			}
			if p.acceptKeyword("DESC") {
				item.Desc = true
			} else {
				p.acceptKeyword("ASC")
			}
			s.OrderBy = append(s.OrderBy, item)
			if !p.acceptOp(",") {
				break
			}
		}
	}
	if p.acceptKeyword("LIMIT") {
		if s.Limit, err = p.expr(); err != nil {
			return nil, err
		}
		if p.acceptKeyword("OFFSET") {
			if s.Offset, err = p.expr(); err != nil {
				return nil, err
			}
		}
	}
	return s, nil
}

// where reads an optional WHERE clause; it returns nil when there is none.
func (p *parser) where() (Expr, error) {
	if !p.acceptKeyword("WHERE") {
		return nil, nil
	}
	return p.expr()
}

// Precedence levels, from the loosest to the tightest binding. Prefix NOT,
// postfix IS [NOT] NULL and prefix minus have levels of their own.
const (
	precOr = iota + 1
	precAnd
	precNot
	precIs
	precCompare
	precAdd
	precMul
	precNeg
)

type binaryOp struct {
	op   Op
	prec int
}

// binaryOps maps operator tokens (operators, or keywords for AND and OR) to
// their operator and level.
var binaryOps = map[string]binaryOp{
	"OR": {OpOr, precOr}, "AND": {OpAnd, precAnd},
	"=": {OpEq, precCompare}, "!=": {OpNe, precCompare}, "<>": {OpNe, precCompare},
	"<": {OpLt, precCompare}, "<=": {OpLe, precCompare},
	">": {OpGt, precCompare}, ">=": {OpGe, precCompare},
	"+": {OpAdd, precAdd}, "-": {OpSub, precAdd},
	"*": {OpMul, precMul}, "/": {OpDiv, precMul}, "%": {OpMod, precMul},
}

// binary returns the binary operator the token stands for, if any.
func binary(t Token) (binaryOp, bool) {
	if t.Kind != TokOp && t.Kind != TokKeyword {
		return binaryOp{}, false
	}
	b, ok := binaryOps[t.Text]
	return b, ok
}

func (p *parser) expr() (Expr, error) { return p.exprAbove(precOr) }

// exprAbove parses an expression whose operators all bind at least as
// tightly as level min. This is precedence climbing: parse one operand, then
// keep taking operators for as long as they bind tightly enough, parsing
// each right-hand side one level up so that operators of the same level
// group to the left.
func (p *parser) exprAbove(min int) (Expr, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxDepth {
		return nil, p.errorAt(p.peek(), "expression nested too deeply")
	}

	var left Expr
	var err error
	switch {
	case p.acceptKeyword("NOT"):
		var x Expr
		if x, err = p.exprAbove(precNot); err != nil {
			return nil, err
		}
		left = &Unary{Op: OpNot, X: x}
	case p.acceptOp("-"):
		var x Expr
		if x, err = p.exprAbove(precNeg); err != nil {
			return nil, err
		}
		left = &Unary{Op: OpNeg, X: x}
	default:
		if left, err = p.primary(); err != nil {
			return nil, err
		}
	}

	for {
		if p.isKeyword("IS") && precIs >= min {
			p.next()
			not := p.acceptKeyword("NOT")
			if err := p.expectKeyword("NULL"); err != nil {
				return nil, err
			}
			left = &IsNull{X: left, Not: not}
			continue
		}
		b, ok := binary(p.peek())
		if !ok || b.prec < min {
			return left, nil
		}
		p.next()
		right, err := p.exprAbove(b.prec + 1)
		if err != nil {
			return nil, err
		}
		left = &Binary{Op: b.op, L: left, R: right}
		// a < b < c reads like a range test but would compare a boolean
		// with c, so comparisons do not chain.
		if next, ok := binary(p.peek()); ok && b.prec == precCompare && next.prec == precCompare {
			return nil, p.errorAt(p.peek(), "comparison operators cannot be chained")
		}
	}
}

// primary parses a literal, a column name, a placeholder or a parenthesized
// expression.
func (p *parser) primary() (Expr, error) {
	t := p.peek()
	switch {
	case t.Kind == TokInt:
		p.next()
		v, err := strconv.ParseInt(t.Text, 10, 64)
		if err != nil {
			return nil, p.errorAt(t, "integer out of range")
		}
		return &IntLit{Value: v}, nil
	case t.Kind == TokString:
		p.next()
		return &StrLit{Value: t.Text}, nil
	case t.Kind == TokParam:
		p.next()
		p.params++
		return &Param{Index: p.params}, nil
	case t.Kind == TokIdent:
		p.next()
		return &ColumnRef{Name: t.Text}, nil
	case p.acceptKeyword("NULL"):
		return &NullLit{}, nil
	case p.acceptOp("("):
		e, err := p.expr()
		if err != nil {
			return nil, err
		}
		if err := p.expectOp(")"); err != nil {
			return nil, err
		}
		return e, nil
	}
	return nil, p.unexpected("an expression")
}
