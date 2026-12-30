package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	calcMaxLen   = 500
	calcMaxDepth = 64
)

// CalcTool returns a deterministic arithmetic calculator.
func CalcTool() Tool {
	return NewFuncTool(
		"calculator",
		"计算数学表达式，避免心算错误。支持 + - * / %（取余）、^（乘方）、括号与小数，例如 (1+2)*3、2^10、17%5。",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"expression": {"type": "string", "description": "要计算的算术表达式，如 (1+2)*3 或 2^10"}
			},
			"required": ["expression"]
		}`),
		func(_ context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Expression string `json:"expression"`
			}
			if err := decodeArgs(args, &in); err != nil {
				return "", err
			}
			v, err := evalExpression(in.Expression)
			if err != nil {
				return "", err
			}
			return strconv.FormatFloat(v, 'g', 12, 64), nil
		},
	)
}

// evalExpression evaluates an arithmetic expression via recursive descent.
func evalExpression(s string) (float64, error) {
	if strings.TrimSpace(s) == "" {
		return 0, fmt.Errorf("expression is required")
	}
	p := &exprParser{src: []rune(s)}
	v, err := p.parseExpr()
	if err != nil {
		return 0, err
	}
	p.skipSpace()
	if p.pos < len(p.src) {
		return 0, fmt.Errorf("unexpected character %q at position %d", string(p.src[p.pos]), p.pos+1)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("result is not a finite number")
	}
	return v, nil
}

type exprParser struct {
	src   []rune
	pos   int
	depth int
}

func (p *exprParser) skipSpace() {
	for p.pos < len(p.src) && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t' || p.src[p.pos] == '\n' || p.src[p.pos] == '\r') {
		p.pos++
	}
}

func (p *exprParser) peek() rune {
	p.skipSpace()
	if p.pos >= len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

func (p *exprParser) parseExpr() (float64, error) {
	left, err := p.parseTerm()
	if err != nil {
		return 0, err
	}
	for {
		switch p.peek() {
		case '+', '-':
			op := p.src[p.pos]
			p.pos++
			right, err := p.parseTerm()
			if err != nil {
				return 0, err
			}
			if op == '+' {
				left += right
			} else {
				left -= right
			}
		default:
			return left, nil
		}
	}
}

func (p *exprParser) parseTerm() (float64, error) {
	left, err := p.parseUnary()
	if err != nil {
		return 0, err
	}
	for {
		switch p.peek() {
		case '*', '/', '%':
			op := p.src[p.pos]
			p.pos++
			right, err := p.parseUnary()
			if err != nil {
				return 0, err
			}
			switch op {
			case '*':
				left *= right
			case '/':
				if right == 0 {
					return 0, fmt.Errorf("division by zero")
				}
				left /= right
			case '%':
				if right == 0 {
					return 0, fmt.Errorf("division by zero")
				}
				left = math.Mod(left, right)
			}
		default:
			return left, nil
		}
	}
}

func (p *exprParser) parseUnary() (float64, error) {
	switch p.peek() {
	case '+':
		p.pos++
		return p.parseUnary()
	case '-':
		p.pos++
		v, err := p.parseUnary()
		return -v, err
	}
	return p.parsePower()
}

func (p *exprParser) parsePower() (float64, error) {
	base, err := p.parsePrimary()
	if err != nil {
		return 0, err
	}
	if p.peek() == '^' {
		p.pos++
		exp, err := p.parseUnary() // right-associative, allows 2^-3
		if err != nil {
			return 0, err
		}
		return math.Pow(base, exp), nil
	}
	return base, nil
}

func (p *exprParser) parsePrimary() (float64, error) {
	c := p.peek()
	if c == 0 {
		return 0, fmt.Errorf("unexpected end of expression")
	}
	if c == '(' {
		p.depth++
		if p.depth > calcMaxDepth {
			return 0, fmt.Errorf("expression is nested too deeply")
		}
		p.pos++
		v, err := p.parseExpr()
		p.depth--
		if err != nil {
			return 0, err
		}
		if p.peek() != ')' {
			return 0, fmt.Errorf("missing closing parenthesis")
		}
		p.pos++
		return v, nil
	}
	if (c >= '0' && c <= '9') || c == '.' {
		return p.parseNumber()
	}
	return 0, fmt.Errorf("unexpected character %q at position %d", string(c), p.pos+1)
}

func (p *exprParser) parseNumber() (float64, error) {
	start := p.pos
	digits := 0
	for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
		p.pos++
		digits++
	}
	if p.pos < len(p.src) && p.src[p.pos] == '.' {
		p.pos++
		for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			p.pos++
			digits++
		}
	}
	if digits == 0 {
		return 0, fmt.Errorf("invalid number at position %d", p.pos+1)
	}
	if p.pos < len(p.src) && (p.src[p.pos] == 'e' || p.src[p.pos] == 'E') {
		save := p.pos
		p.pos++
		if p.pos < len(p.src) && (p.src[p.pos] == '+' || p.src[p.pos] == '-') {
			p.pos++
		}
		expDigits := 0
		for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			p.pos++
			expDigits++
		}
		if expDigits == 0 {
			p.pos = save // not an exponent; let the caller report the stray 'e'
		}
	}
	v, err := strconv.ParseFloat(string(p.src[start:p.pos]), 64)
	if err != nil {
		return 0, fmt.Errorf("invalid number %q", string(p.src[start:p.pos]))
	}
	return v, nil
}
