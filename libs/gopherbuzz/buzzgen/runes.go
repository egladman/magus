package buzzgen

import "go/ast"

func runesFamily() family {
	return family{name: "runes", support: runesSupport}
}

// rangeString lowers for key, val := range over, where over is a string.
// Go walks runes and a Buzz str holds bytes, so the loop decodes each rune
// from the byte it starts at.
func (f *fn) rangeString(s *ast.RangeStmt, key, val, over string) error {
	keyword := func(e ast.Expr) string {
		if id, ok := e.(*ast.Ident); ok && f.assigned[f.info.Defs[id]] {
			return "var"
		}
		return "final"
	}
	f.u.helper("runes")
	text, at, packed := f.temp("text"), f.temp("at"), f.temp("packed")
	// The block keeps the loop's own names out of the code after it.
	f.line("{")
	f.depth++
	f.line("final %s: str = %s;", text, over)
	f.line("var %s: int = 0;", at)
	f.line("while (%s < %s.len()) {", at, text)
	f.depth++
	f.line("final %s: int = %s\\decodeRune(%s, at: %s);", packed, supportName, text, at)
	if key != "" {
		f.line("%s %s: int = %s;", keyword(s.Key), key, at)
	}
	if val != "" {
		f.line("%s %s: int = %s >> 2;", keyword(s.Value), val, packed)
	}
	// The step comes before the body, so a continue cannot skip it.
	f.line("%s = %s + (%s & 3) + 1;", at, at, packed)
	f.depth--
	if err := f.block(s.Body.List); err != nil {
		return err
	}
	f.line("}")
	f.depth--
	f.line("}")
	return nil
}

const runesSupport = `
// decodeRune reads the rune that starts at byte at of text, as Go's range
// over a string does. It returns the rune times four, plus its width in
// bytes less one. Bytes that are not UTF-8 read as U+FFFD, one byte wide.
export fun decodeRune(text: str, at: int) > int {
    final bad = 65533 * 4;
    final b0 = text.byte(at);
    if (b0 < 128) {
        return b0 * 4;
    }
    final rest = text.len() - at;
    if (b0 < 194 or b0 > 244 or rest < 2) {
        return bad;
    }
    // The second byte's range depends on the first: it is what rules out
    // overlong forms, surrogates and values past U+10FFFF.
    var least = 128;
    var most = 191;
    if (b0 == 224) {
        least = 160;
    } else if (b0 == 237) {
        most = 159;
    } else if (b0 == 240) {
        least = 144;
    } else if (b0 == 244) {
        most = 143;
    }
    final b1 = text.byte(at + 1);
    if (b1 < least or b1 > most) {
        return bad;
    }
    if (b0 < 224) {
        return ((b0 - 192) * 64 + (b1 - 128)) * 4 + 1;
    }
    if (rest < 3) {
        return bad;
    }
    final b2 = text.byte(at + 2);
    if (b2 < 128 or b2 > 191) {
        return bad;
    }
    if (b0 < 240) {
        return ((b0 - 224) * 4096 + (b1 - 128) * 64 + (b2 - 128)) * 4 + 2;
    }
    if (rest < 4) {
        return bad;
    }
    final b3 = text.byte(at + 3);
    if (b3 < 128 or b3 > 191) {
        return bad;
    }
    return ((b0 - 240) * 262144 + (b1 - 128) * 4096 + (b2 - 128) * 64 + (b3 - 128)) * 4 + 3;
}
`
