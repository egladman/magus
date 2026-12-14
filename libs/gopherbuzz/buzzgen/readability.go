package buzzgen

import (
	"go/token"
	"strings"
)

// Keep a short getter on one line. Test the emitted body because even a
// single Go return can require several statements in Buzz.
func functionText(signature, body string) string {
	line := strings.TrimSpace(body)
	if strings.HasPrefix(line, "return ") && !strings.Contains(line, "\n") {
		if short := signature + " { " + line + " }"; len(short) <= 80 {
			return short + "\n"
		}
	}
	return signature + " {\n" + body + "}\n"
}

// Buzz groups all bitwise operators together and gives shifts their own
// precedence. Go's token.Precedence would change the meaning of a + b | c.
func buzzPrecedence(op token.Token) int {
	switch op {
	case token.LOR:
		return 1
	case token.LAND:
		return 2
	case token.EQL, token.NEQ:
		return 3
	case token.LSS, token.LEQ, token.GTR, token.GEQ:
		return 4
	case token.ADD, token.SUB:
		return 5
	case token.AND, token.OR, token.XOR:
		return 6
	case token.SHL, token.SHR:
		return 7
	case token.MUL, token.QUO, token.REM:
		return 8
	default:
		return 9 // unary
	}
}
