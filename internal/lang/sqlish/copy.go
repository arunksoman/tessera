package sqlish

// ClientCopy returns "STDIN" or "STDOUT" when stmt is a COPY that streams data through the
// client, and "" otherwise. COPY cannot be wrapped (PREPARE, EXPLAIN, and PL/pgSQL refuse
// it), so looking at a top-level COPY is enough.
func (d Dialect) ClientCopy(stmt string) string {
	toks := d.lex(stmt)
	if len(toks) == 0 || toks[0].upper != "COPY" {
		return ""
	}
	for i, t := range toks[1:] {
		if t.kind == tokSemi {
			return ""
		}
		// The source or target follows the first FROM or TO outside the parens of a query.
		if t.kind == tokWord && t.paren == 0 && (t.upper == "FROM" || t.upper == "TO") {
			if i+2 < len(toks) && toks[i+2].kind == tokWord && (toks[i+2].upper == "STDIN" || toks[i+2].upper == "STDOUT") {
				return toks[i+2].upper
			}
			return ""
		}
	}
	return ""
}
