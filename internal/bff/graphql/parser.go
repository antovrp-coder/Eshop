package graphql

import (
	"errors"
	"fmt"
	"unicode"
)

// ParsedOperation represents a parsed top-level GraphQL query or mutation.
type ParsedOperation struct {
	Type   string   // "query" or "mutation"
	Name   string   // optional operation name
	Fields []string // root selection field names (ignoring aliases)
}

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokName
	tokLBrace
	tokRBrace
	tokLParen
	tokRParen
	tokColon
	tokOther
)

type token struct {
	kind tokenKind
	val  string
}

type lexer struct {
	src []rune
	pos int
}

func (l *lexer) skipIgnored() {
	for l.pos < len(l.src) {
		ch := l.src[l.pos]
		if unicode.IsSpace(ch) || ch == ',' {
			l.pos++
			continue
		}
		if ch == '#' {
			for l.pos < len(l.src) && l.src[l.pos] != '\n' {
				l.pos++
			}
			continue
		}
		break
	}
}

func (l *lexer) next() (token, error) {
	l.skipIgnored()
	if l.pos >= len(l.src) {
		return token{kind: tokEOF}, nil
	}

	ch := l.src[l.pos]
	switch ch {
	case '{':
		l.pos++
		return token{kind: tokLBrace, val: "{"}, nil
	case '}':
		l.pos++
		return token{kind: tokRBrace, val: "}"}, nil
	case '(':
		l.pos++
		return token{kind: tokLParen, val: "("}, nil
	case ')':
		l.pos++
		return token{kind: tokRParen, val: ")"}, nil
	case ':':
		l.pos++
		return token{kind: tokColon, val: ":"}, nil
	case '"':
		// Skip single or block string literal.
		if l.pos+2 < len(l.src) && l.src[l.pos+1] == '"' && l.src[l.pos+2] == '"' {
			l.pos += 3
			for l.pos+2 < len(l.src) {
				if l.src[l.pos] == '"' && l.src[l.pos+1] == '"' && l.src[l.pos+2] == '"' {
					l.pos += 3
					return token{kind: tokOther}, nil
				}
				l.pos++
			}
			return token{}, errors.New("unterminated block string in GraphQL document")
		}
		l.pos++
		for l.pos < len(l.src) {
			if l.src[l.pos] == '\\' {
				l.pos += 2
				continue
			}
			if l.src[l.pos] == '"' {
				l.pos++
				return token{kind: tokOther}, nil
			}
			l.pos++
		}
		return token{}, errors.New("unterminated string in GraphQL document")
	}

	if ch == '_' || unicode.IsLetter(ch) {
		start := l.pos
		l.pos++
		for l.pos < len(l.src) && (l.src[l.pos] == '_' || unicode.IsLetter(l.src[l.pos]) || unicode.IsDigit(l.src[l.pos])) {
			l.pos++
		}
		return token{kind: tokName, val: string(l.src[start:l.pos])}, nil
	}

	l.pos++
	return token{kind: tokOther, val: string(ch)}, nil
}

// ParseOperation parses a GraphQL query or mutation document and returns its operation type, name, and root field selections.
func ParseOperation(doc string) (*ParsedOperation, error) {
	l := &lexer{src: []rune(doc)}
	var tokens []token
	for {
		tok, err := l.next()
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, tok)
		if tok.kind == tokEOF {
			break
		}
	}

	op := &ParsedOperation{Type: "query"}
	i := 0
	if tokens[i].kind == tokEOF {
		return nil, errors.New("empty GraphQL query")
	}

	// Optional operation type + name + variable definitions before root '{'
	if tokens[i].kind == tokName && (tokens[i].val == "query" || tokens[i].val == "mutation" || tokens[i].val == "subscription") {
		op.Type = tokens[i].val
		i++
		if tokens[i].kind == tokName {
			op.Name = tokens[i].val
			i++
		}
		if tokens[i].kind == tokLParen {
			nextIdx, err := skipBalanced(tokens, i, tokLParen, tokRParen)
			if err != nil {
				return nil, err
			}
			i = nextIdx
		}
		// Skip optional directives before root selection set
		for tokens[i].kind != tokLBrace && tokens[i].kind != tokEOF {
			i++
		}
	}

	if tokens[i].kind != tokLBrace {
		return nil, fmt.Errorf("expected '{' to start selection set, got %q", tokens[i].val)
	}
	i++ // consume '{'

	for i < len(tokens) && tokens[i].kind != tokRBrace {
		if tokens[i].kind == tokEOF {
			return nil, errors.New("unterminated selection set: missing '}'")
		}
		if tokens[i].kind != tokName {
			i++
			continue
		}

		fieldName := tokens[i].val
		i++

		// Handle field alias: alias: actualFieldName
		if i < len(tokens) && tokens[i].kind == tokColon {
			i++
			if i >= len(tokens) || tokens[i].kind != tokName {
				return nil, errors.New("expected field name after alias ':'")
			}
			fieldName = tokens[i].val
			i++
		}

		op.Fields = append(op.Fields, fieldName)

		// Skip field arguments (...)
		if i < len(tokens) && tokens[i].kind == tokLParen {
			nextIdx, err := skipBalanced(tokens, i, tokLParen, tokRParen)
			if err != nil {
				return nil, err
			}
			i = nextIdx
		}

		// Skip nested selection set {...}
		if i < len(tokens) && tokens[i].kind == tokLBrace {
			nextIdx, err := skipBalanced(tokens, i, tokLBrace, tokRBrace)
			if err != nil {
				return nil, err
			}
			i = nextIdx
		}
	}

	if i >= len(tokens) || tokens[i].kind != tokRBrace {
		return nil, errors.New("unterminated selection set: missing '}'")
	}
	if len(op.Fields) == 0 {
		return nil, errors.New("selection set must contain at least one field")
	}

	return op, nil
}

func skipBalanced(tokens []token, start int, openKind, closeKind tokenKind) (int, error) {
	depth := 0
	for i := start; i < len(tokens); i++ {
		if tokens[i].kind == openKind {
			depth++
		} else if tokens[i].kind == closeKind {
			depth--
			if depth == 0 {
				return i + 1, nil
			}
		} else if tokens[i].kind == tokEOF {
			break
		}
	}
	return 0, errors.New("unbalanced delimiter in GraphQL document")
}
