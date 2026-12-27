package main

import "strings"

type scriptToken struct {
	text  string
	line  int
	value bool
}

func identifierStart(b byte) bool {
	return b == '_' || b == '$' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 128
}

func identifierPart(b byte) bool {
	return identifierStart(b) || b >= '0' && b <= '9'
}

func (tok scriptToken) is(s string) bool {
	return !tok.value && tok.text == s
}

func scriptTokens(src string, python bool) ([]scriptToken, bool) {
	var tokens []scriptToken
	var templates []int
	opaque := false
	line := 1
	for i := 0; i < len(src); {
		start := i
		b := src[i]
		if b == '\n' {
			line++
		}
		if b <= ' ' {
			i++
			continue
		}
		if python && b == '#' || !python && (strings.HasPrefix(src[i:], "//") || i == 0 && strings.HasPrefix(src, "#!")) {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		}
		if !python && strings.HasPrefix(src[i:], "/*") {
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return tokens, true
			}
			i += end + 4
			line += strings.Count(src[start:i], "\n")
			continue
		}
		if !python && b == '/' && regexPosition(tokens) {
			if end := regexEnd(src, i); end > i {
				tokens = append(tokens, scriptToken{line: line, value: true})
				i = end
				continue
			}
		}
		if !python && b == '`' {
			end, interpolated := templateSegment(src, i+1)
			if end == len(src) {
				return tokens, true
			}
			content := src[i+1 : end]
			if interpolated || strings.Contains(content, "\\") {
				content = ""
			}
			tokens = append(tokens, scriptToken{text: content, line: line, value: true})
			i = end + 1
			if interpolated {
				opaque = true
				templates = append(templates, 1)
				i++
				tokens = append(tokens, scriptToken{text: "{", line: line})
			}
			line += strings.Count(src[start:i], "\n")
			continue
		}
		if len(templates) > 0 {
			depth := &templates[len(templates)-1]
			switch b {
			case '{':
				(*depth)++
			case '}':
				(*depth)--
				if *depth == 0 {
					tokens = append(tokens, scriptToken{text: "}", line: line})
					end, interpolated := templateSegment(src, i+1)
					if end == len(src) {
						return tokens, true
					}
					i = end + 1
					if interpolated {
						*depth = 1
						i++
						tokens = append(tokens, scriptToken{text: "{", line: line})
					} else {
						templates = templates[:len(templates)-1]
					}
					line += strings.Count(src[start:i], "\n")
					continue
				}
			}
		}
		if b == '\'' || b == '"' {
			delim := string(b)
			if python && strings.HasPrefix(src[i:], strings.Repeat(delim, 3)) {
				delim = strings.Repeat(delim, 3)
			}
			if python && pythonFormatted(src, i) {
				end, ok := skipPythonFormatted(src, i+len(delim), delim, 0)
				if !ok {
					return tokens, true
				}
				opaque = true
				tokens = append(tokens, scriptToken{line: line, value: true})
				i = end
				line += strings.Count(src[start:i], "\n")
				continue
			}
			i += len(delim)
			body := i
			escaped := false
			for i < len(src) && !strings.HasPrefix(src[i:], delim) {
				if src[i] == '\\' {
					escaped = true
					i++
					if i == len(src) {
						break
					}
				}
				i++
			}
			if i == len(src) {
				return tokens, true
			}
			content := src[body:i]
			if escaped {
				content = ""
			}
			tokens = append(tokens, scriptToken{text: content, line: line, value: true})
			i += len(delim)
			line += strings.Count(src[start:i], "\n")
			continue
		}
		i++
		if identifierPart(b) {
			for i < len(src) && identifierPart(src[i]) {
				i++
			}
		} else if b == '=' && i < len(src) && (src[i] == '=' || !python && src[i] == '>') {
			i++
			if !python && src[i-1] == '=' && i < len(src) && src[i] == '=' {
				i++
			}
		}
		tokens = append(tokens, scriptToken{text: src[start:i], line: line})
	}
	return tokens, opaque
}

func pythonFormatted(src string, quote int) bool {
	start := quote
	for start > 0 && identifierPart(src[start-1]) {
		start--
	}
	switch strings.ToLower(src[start:quote]) {
	case "f", "fr", "rf", "t", "tr", "rt":
		return true
	}
	return false
}

// Skip a formatted string or a replacement field's format specifier. A format
// specifier ends at its closing brace and may contain nested replacement fields.
func skipPythonFormatted(src string, i int, end string, depth int) (int, bool) {
	for i < len(src) {
		switch {
		case strings.HasPrefix(src[i:], end):
			return i + len(end), true
		case len(end) == 1 && end != "}" && (src[i] == '\n' || src[i] == '\r'):
			return 0, false
		case src[i] == '\\' && i+1 < len(src) && src[i+1] != '{' && src[i+1] != '}':
			i += 2
		case src[i] == '{':
			if end != "}" && strings.HasPrefix(src[i:], "{{") {
				i += 2
				continue
			}
			next, ok := skipPythonField(src, i+1, depth+1)
			if !ok {
				return 0, false
			}
			i = next
		default:
			i++
		}
	}
	return 0, false
}

func skipPythonField(src string, i, depth int) (int, bool) {
	if depth > 128 {
		return 0, false
	}
	nested := 0
	for i < len(src) {
		switch src[i] {
		case '(', '[', '{':
			nested++
		case ')', ']', '}':
			if nested == 0 {
				return i + 1, src[i] == '}'
			}
			nested--
		case ':':
			if nested == 0 {
				return skipPythonFormatted(src, i+1, "}", depth)
			}
		case '#':
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		case '\'', '"':
			delim := string(src[i])
			if triple := strings.Repeat(delim, 3); strings.HasPrefix(src[i:], triple) {
				delim = triple
			}
			if pythonFormatted(src, i) {
				next, ok := skipPythonFormatted(src, i+len(delim), delim, depth)
				if !ok {
					return 0, false
				}
				i = next
				continue
			}
			i += len(delim)
			for i < len(src) && !strings.HasPrefix(src[i:], delim) {
				if src[i] == '\\' {
					i++
				}
				i++
			}
			i += len(delim)
			continue
		}
		i++
	}
	return 0, false
}

func templateSegment(src string, start int) (end int, interpolated bool) {
	for i := start; i < len(src); i++ {
		switch src[i] {
		case '\\':
			i++
		case '`':
			return i, false
		case '$':
			if i+1 < len(src) && src[i+1] == '{' {
				return i, true
			}
		}
	}
	return len(src), false
}

func regexPosition(tokens []scriptToken) bool {
	if len(tokens) == 0 {
		return true
	}
	last := tokens[len(tokens)-1]
	if last.value {
		return false
	}
	switch last.text {
	case "=", "==", "===", "=>", "(", "[", "{", "}", ",", ";", ":", "!", "?", "&", "|", ">", "+", "-", "*", "%", "^", "~",
		"return", "throw", "case", "yield":
		return true
	case ")":
		depth := 1
		for i := len(tokens) - 2; i >= 0; i-- {
			if tokens[i].is(")") {
				depth++
			} else if tokens[i].is("(") {
				depth--
				if depth == 0 && i > 0 {
					switch tokens[i-1].text {
					case "if", "while", "for", "with":
						return true
					}
					return false
				}
			}
		}
	}
	return false
}

func regexEnd(src string, start int) int {
	inClass := false
	for i := start + 1; i < len(src) && src[i] != '\n' && src[i] != '\r'; i++ {
		switch src[i] {
		case '\\':
			i++
		case '[':
			inClass = true
		case ']':
			inClass = false
		case '/':
			if !inClass {
				i++
				for i < len(src) && identifierPart(src[i]) {
					i++
				}
				return i
			}
		}
	}
	return start
}

// Track enclosure for each token and the matching end of each opening token.
// An unmatched opener has no closing entry.
func scriptGroups(tokens []scriptToken) (parents, ends []int) {
	parents = make([]int, len(tokens))
	ends = make([]int, len(tokens))
	var openings []int
	for i, tok := range tokens {
		parents[i] = -1
		if n := len(openings); n != 0 {
			parents[i] = openings[n-1]
		}
		if tok.value {
			continue
		}
		switch tok.text {
		case "(", "[", "{":
			openings = append(openings, i)
		case ")", "]", "}":
			if open := parents[i]; open >= 0 {
				pair := tokens[open].text + tok.text
				if pair == "()" || pair == "[]" || pair == "{}" {
					ends[open] = i
					openings = openings[:len(openings)-1]
				}
			}
		}
	}
	return parents, ends
}

func scanScript(inv *inventory, file, source string, python bool) {
	tokens, opaque := scriptTokens(source, python)
	inv.dynamic = inv.dynamic || opaque
	if python && opaque {
		inv.incomplete = append(inv.incomplete, file)
	}
	parents, ends := scriptGroups(tokens)
	at := func(i int) scriptToken {
		if i < 0 || i >= len(tokens) {
			return scriptToken{}
		}
		return tokens[i]
	}
	matches := func(i int, parts ...string) bool {
		for j, part := range parts {
			if !at(i + j).is(part) {
				return false
			}
		}
		return true
	}
	sequenceWrite := func(start, end int) bool {
		for {
			parent := parents[start]
			if python && parent < 0 {
				// An unparenthesized target list can only continue after a comma.
				if !at(end).is(",") {
					return false
				}
				for j := end + 1; j < len(tokens) && at(j).line == at(end).line && !at(j).is(";"); j++ {
					if at(j).is("lambda") {
						// A lambda is a value, and its parameter defaults can contain "=".
						return false
					}
					if at(j).is("=") {
						return true
					}
					if ends[j] != 0 {
						j = ends[j]
					}
				}
				return false
			}
			if parent < 0 || ends[parent] == 0 {
				return false
			}
			open, close := at(parent), ends[parent]
			if end != close && !at(end).is(",") {
				return false
			}
			if !python && matches(start-3, ".", ".", ".") {
				start -= 3
			} else if python && at(start-1).is("*") {
				start--
			}
			if start != parent+1 && !at(start-1).is(",") &&
				!(!python && open.is("{") && at(start-1).is(":")) {
				return false
			}
			if python && open.is("{") {
				return false
			}
			// Distinguish a grouping or pattern from a call or subscript.
			before := at(parent - 1)
			if (open.is("(") || open.is("[")) && (!python || before.line == open.line) &&
				(before.value || before.is(")") || before.is("]") ||
					len(before.text) > 0 && identifierPart(before.text[0])) {
				return false
			}
			if at(close + 1).is("=") {
				return true
			}
			start, end = parent, close+1
		}
	}
	writeOnly := func(start, end int) bool {
		for at(start-1).is("(") && at(end).is(")") {
			start--
			end++
		}
		if at(end).is("=") {
			return true
		}
		if at(end).is(".") || at(end).is("[") || at(end).is("(") || matches(end, "?", ".") ||
			!python && (matches(end, "+", "+") || matches(end, "-", "-")) {
			return false
		}
		if python {
			return at(start-1).is("del") || sequenceWrite(start, end)
		}
		return at(start-1).is("delete") && !at(start-2).is(".") || sequenceWrite(start, end)
	}
	readKey := func(i, key int, end string, allowDefault bool) {
		arg := at(key)
		next := at(key + 1)
		if arg.value && (next.is(end) || allowDefault && next.is(",")) {
			inv.reference(file, at(i).line, arg.text)
		} else {
			inv.dynamic = true
		}
	}
	readIndex := func(start, base, open int) {
		close := open + 1
		depth := 1
		for close < len(tokens) {
			if at(close).is("[") {
				depth++
			} else if at(close).is("]") {
				depth--
				if depth == 0 {
					break
				}
			}
			close++
		}
		if close == len(tokens) || !writeOnly(start, close+1) {
			readKey(base, open+1, "]", false)
		}
	}
	for i := range tokens {
		if python {
			if at(i - 1).is(".") {
				continue
			}
			switch {
			case matches(i, "os", ".", "getenv", "("):
				readKey(i, i+4, ")", true)
			case matches(i, "os", ".", "environ", ".", "get", "("):
				readKey(i, i+6, ")", true)
			case matches(i, "os", ".", "environ", "["):
				readIndex(i, i, i+3)
			case matches(i, "os", ".", "getenv"), matches(i, "os", ".", "environ"),
				matches(i, "os", ".", "environb"), matches(i, "os", ".", "getenvb"),
				matches(i, "from", "os", "import"), matches(i, "os", "as"):
				inv.dynamic = true
			}
			continue
		}
		start, tail := i, 0
		switch {
		case matches(i, "process", ".", "env") && (!at(i-1).is(".") || at(i-2).is("globalThis") || at(i-2).is("global")):
			tail = i + 3
			if at(i - 1).is(".") {
				start = i - 2
			}
		case matches(i, "import", ".", "meta", ".", "env"):
			tail = i + 5
		case matches(i, "process"),
			matches(i, "import", ".", "meta", "["), matches(i, "import", ".", "meta", "?"),
			at(i).value && (at(i).text == "node:process" || at(i).text == "process") &&
				(at(i-1).is("from") || at(i-1).is("import") || matches(i-2, "require", "(") || matches(i-2, "import", "(")):
			inv.dynamic = true
			continue
		default:
			continue
		}
		switch {
		case at(tail).is("["):
			readIndex(start, i, tail)
		case at(tail).is(".") && !at(tail+1).value && len(at(tail+1).text) > 0 &&
			identifierStart(at(tail + 1).text[0]):
			if !writeOnly(start, tail+2) {
				inv.reference(file, at(i).line, at(tail+1).text)
			}
		default:
			inv.dynamic = true
		}
	}
}
