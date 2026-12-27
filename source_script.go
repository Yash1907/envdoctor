package main

import "strings"

type scriptToken struct {
	text  string
	line  int
	value bool
	field bool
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

func scriptTokens(src string, python bool, line int, comment func(int, string, bool)) ([]scriptToken, bool) {
	var tokens []scriptToken
	var templates []int
	opaque := false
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
			lineStart := strings.LastIndexByte(src[:start], '\n') + 1
			standalone := strings.TrimSpace(src[lineStart:start]) == ""
			if python {
				comment(line, src[start+1:i], standalone)
			} else if strings.HasPrefix(src[start:i], "//") {
				comment(line, src[start+2:i], standalone)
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
				if len(tokens) > 0 {
					tokens = tokens[:len(tokens)-1]
				}
				var fields []scriptToken
				fieldOffset, fieldLine := start, line
				end, ok := skipPythonFormatted(src, i+len(delim), delim, 0, func(from, to int) {
					fieldLine += strings.Count(src[fieldOffset:from], "\n")
					fieldOffset = from
					expr, incomplete := scriptTokens(src[from:to], true, fieldLine, func(line int, text string, standalone bool) {
						comment(line, text, standalone && line != fieldLine)
					})
					opaque = opaque || incomplete || len(expr) == 0
					fields = append(fields, scriptToken{text: "{", line: fieldLine})
					for _, token := range expr {
						token.field = true
						fields = append(fields, token)
					}
					fields = append(fields, scriptToken{text: "}", line: fieldLine})
				})
				if !ok {
					return tokens, true
				}
				tokens = append(tokens, scriptToken{line: line, value: true})
				tokens = append(tokens, fields...)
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
func skipPythonFormatted(src string, i int, end string, depth int, field func(int, int)) (int, bool) {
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
			next, ok := skipPythonField(src, i+1, depth+1, field)
			if !ok {
				return 0, false
			}
			i = next
		case src[i] == '}' && end != "}":
			if !strings.HasPrefix(src[i:], "}}") {
				return 0, false
			}
			i += 2
		default:
			i++
		}
	}
	return 0, false
}

func skipPythonField(src string, i, depth int, field func(int, int)) (int, bool) {
	if depth > 128 {
		return 0, false
	}
	start, expressionEnd := i, -1
	var closers []byte
	emit := func(end int) {
		if field != nil {
			if expressionEnd >= 0 {
				end = expressionEnd
			}
			field(start, end)
		}
	}
	for i < len(src) {
		switch src[i] {
		case '(', '[', '{':
			closers = append(closers, map[byte]byte{'(': ')', '[': ']', '{': '}'}[src[i]])
		case ')', ']', '}':
			if len(closers) == 0 {
				if src[i] == '}' {
					emit(i)
				}
				return i + 1, src[i] == '}'
			}
			if closers[len(closers)-1] != src[i] {
				return 0, false
			}
			closers = closers[:len(closers)-1]
		case ':':
			if len(closers) == 0 {
				emit(i)
				return skipPythonFormatted(src, i+1, "}", depth, field)
			}
		case '!', '=':
			if len(closers) == 0 && expressionEnd < 0 {
				suffix := strings.TrimLeft(src[i+1:], " \t")
				if src[i] == '!' && !strings.HasPrefix(suffix, "=") ||
					src[i] == '=' && len(suffix) > 0 && strings.ContainsRune("!}:\n", rune(suffix[0])) {
					expressionEnd = i
				}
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
				next, ok := skipPythonFormatted(src, i+len(delim), delim, depth, nil)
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
	tokens, opaque := scriptTokens(source, python, 1, func(line int, comment string, standalone bool) {
		inv.addIgnore(file, line, comment, standalone)
	})
	inv.dynamic = inv.dynamic || opaque
	incomplete := python && opaque
	markDynamic := func(i int) {
		inv.dynamic = true
		incomplete = incomplete || python && tokens[i].field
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
		if arg.value && validName(arg.text) && (next.is(end) || allowDefault && next.is(",")) {
			inv.reference(file, at(i).line, arg.text)
		} else {
			markDynamic(i)
		}
	}
	defer func() {
		if incomplete {
			inv.incomplete = append(inv.incomplete, file)
		}
	}()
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
	identifier := func(i int) bool {
		tok := at(i)
		return !tok.value && len(tok.text) > 0 && identifierStart(tok.text[0])
	}
	declaration := func(i int) bool {
		return at(i).is("const") || at(i).is("let") || at(i).is("var")
	}
	simpleDestructure := func(open, close int) bool {
		for i := open + 1; i < close; {
			key := at(i)
			if !validName(key.text) {
				return false
			}
			inv.reference(file, key.line, key.text)
			i++
			if at(i).is(":") {
				if !identifier(i + 1) {
					return false
				}
				i += 2
			}
			if at(i).is("=") {
				i++
				for i < close && !at(i).is(",") {
					if ends[i] != 0 {
						i = ends[i]
					}
					i++
				}
			}
			if i == close {
				return true
			}
			if !at(i).is(",") {
				return false
			}
			i++
		}
		return true
	}
	pythonModules := map[string]bool{"os": true}
	pythonImports := make(map[string]string)
	type aliasBinding struct {
		name  string
		group int
	}
	jsAliases := make(map[aliasBinding]bool)
	jsScope := func(i int) int {
		for group := parents[i]; group >= 0; group = parents[group] {
			if at(group).is("{") {
				return group
			}
		}
		return -1
	}
	jsAlias := func(i int) bool {
		group := jsScope(i)
		for {
			if value, exists := jsAliases[aliasBinding{at(i).text, group}]; exists {
				return value
			}
			if group < 0 {
				return false
			}
			group = jsScope(group)
		}
	}
	for i := 0; i < len(tokens); i++ {
		if python {
			if at(i - 1).is(".") {
				continue
			}
			if matches(i, "import", "os", "as") && identifier(i+3) {
				pythonModules[at(i+3).text] = true
				i += 3
				continue
			}
			if matches(i, "from", "os", "import") {
				j := i + 3
				if at(j).is("(") {
					j++
				}
				for identifier(j) || at(j).is("*") {
					binding := at(j).text
					if binding == "*" || binding == "getenvb" || binding == "environb" {
						markDynamic(i)
					}
					name := binding
					j++
					if at(j).is("as") && identifier(j+1) {
						name = at(j + 1).text
						j += 2
					}
					if binding == "getenv" || binding == "environ" {
						pythonImports[name] = binding
					}
					if !at(j).is(",") {
						break
					}
					j++
				}
				i = j - 1
				continue
			}
			if at(i).value {
				continue
			}
			binding, tail := pythonImports[at(i).text], i+1
			if pythonModules[at(i).text] && at(i+1).is(".") {
				binding, tail = at(i+2).text, i+3
			}
			switch {
			case binding == "getenv" && at(tail).is("("):
				readKey(i, tail+1, ")", true)
			case binding == "environ" && matches(tail, ".", "get", "("):
				readKey(i, tail+3, ")", true)
			case binding == "environ" && at(tail).is("["):
				readIndex(i, i, tail)
			case binding == "getenv", binding == "environ", binding == "getenvb", binding == "environb":
				markDynamic(i)
			}
			continue
		}
		if declaration(i) && identifier(i+1) {
			jsAliases[aliasBinding{at(i + 1).text, jsScope(i + 1)}] = false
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
		case identifier(i) && !at(i-1).is(".") && !declaration(i-1) && jsAlias(i):
			tail = i + 1
			if at(tail).is("=") {
				jsAliases[aliasBinding{at(i).text, jsScope(i)}] = false
			}
		case matches(i, "process"),
			matches(i, "import", ".", "meta", "["), matches(i, "import", ".", "meta", "?"),
			at(i).value && (at(i).text == "node:process" || at(i).text == "process") &&
				(at(i-1).is("from") || at(i-1).is("import") || matches(i-2, "require", "(") || matches(i-2, "import", "(")):
			inv.dynamic = true
			continue
		default:
			continue
		}
		endsExpression := at(tail).line == 0 || at(tail).line > at(tail-1).line ||
			at(tail).is(";") || at(tail).is(",") || at(tail).is("}")
		if endsExpression && !at(tail).is("[") && !at(tail).is(".") && at(start-1).is("=") {
			target := start - 2
			if identifier(target) && declaration(target-1) {
				jsAliases[aliasBinding{at(target).text, jsScope(target)}] = true
				continue
			}
			if at(target).is("}") && parents[target] >= 0 && declaration(parents[target]-1) &&
				simpleDestructure(parents[target], target) {
				continue
			}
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
