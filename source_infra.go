package main

import (
	"bytes"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

func infrastructureFile(file string) string {
	name := path.Base(file)
	if strings.HasSuffix(path.Dir(file), "/.github/workflows") || path.Dir(file) == ".github/workflows" {
		if ext := path.Ext(name); ext == ".yml" || ext == ".yaml" {
			return "workflow"
		}
	}
	switch name {
	case "docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml":
		return "compose"
	}
	if name == "Dockerfile" || strings.HasPrefix(name, "Dockerfile.") || strings.HasSuffix(name, ".Dockerfile") {
		return "docker"
	}
	return ""
}

func scanInfrastructure(inv *inventory, file, kind string, data []byte) error {
	inv.hashComments(file, string(data), kind != "docker")
	if kind == "docker" {
		scanDocker(inv, file, string(data))
		return nil
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	resolver := yamlResolver{active: make(map[*yaml.Node]bool), remaining: 100_000}
	for {
		var root yaml.Node
		if err := decoder.Decode(&root); err != nil {
			if err == io.EOF {
				if resolver.incomplete {
					inv.dynamic = true
					inv.incomplete = append(inv.incomplete, file)
				}
				return nil
			}
			// Decoder errors can contain source values.
			return fmt.Errorf("could not parse YAML file %q", file)
		}
		if len(root.Content) == 0 {
			continue
		}
		resolved := resolver.resolve(root.Content[0], 0)
		if resolved == nil {
			continue
		}
		if kind == "compose" {
			scanCompose(inv, file, resolved)
		} else {
			scanWorkflow(inv, file, resolved)
		}
	}
}

type dockerWord struct {
	text string
	line int
}

func dockerWords(lines []dockerWord) []dockerWord {
	var result []dockerWord
	var word strings.Builder
	var quote byte
	start := 0
	for _, line := range lines {
		for i := 0; i < len(line.text); i++ {
			b := line.text[i]
			if quote == 0 && (b == ' ' || b == '\t') {
				if word.Len() != 0 {
					result = append(result, dockerWord{word.String(), start})
					word.Reset()
				}
				continue
			}
			if word.Len() == 0 {
				start = line.line
			}
			word.WriteByte(b)
			if b == '\\' && quote != '\'' && i+1 < len(line.text) {
				i++
				word.WriteByte(line.text[i])
			} else if b == quote {
				quote = 0
			} else if quote == 0 && (b == '\'' || b == '"') {
				quote = b
			}
		}
	}
	if word.Len() != 0 {
		result = append(result, dockerWord{word.String(), start})
	}
	return result
}

func scanDocker(inv *inventory, file, source string) {
	var lines []dockerWord
	for i, line := range strings.Split(source, "\n") {
		line = strings.TrimRight(line, " \t\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasSuffix(line, "\\") && !strings.HasSuffix(line, "\\\\") {
			lines = append(lines, dockerWord{line[:len(line)-1], i + 1})
			continue
		}
		lines = append(lines, dockerWord{line, i + 1})
		scanDockerInstruction(inv, file, dockerWords(lines))
		lines = lines[:0]
	}
	if len(lines) != 0 {
		inv.dynamic = true
	}
}

func scanDockerInstruction(inv *inventory, file string, words []dockerWord) {
	if len(words) < 2 {
		return
	}
	instruction := strings.ToUpper(words[0].text)
	if instruction != "ENV" && instruction != "ARG" {
		return
	}
	for i, word := range words[1:] {
		name, value, assigned := strings.Cut(word.text, "=")
		if !validName(name) {
			continue
		}
		legacy := instruction == "ENV" && i == 0 && !assigned
		at := location{file, word.line}
		inv.define(name, at)
		if legacy {
			var parts []string
			for _, part := range words[2:] {
				parts = append(parts, part.text)
				recordInterpolations(inv, location{file, part.line}, interpolations(part.text, true))
			}
			value = strings.Join(parts, " ")
		} else {
			recordInterpolations(inv, at, interpolations(value, true))
		}
		// Leave shell escapes and concatenated quoted fragments out of drift.
		if len(value) >= 2 && (value[0] == '\'' || value[0] == '"') &&
			value[0] == value[len(value)-1] && !strings.ContainsRune(value[1:len(value)-1], rune(value[0])) {
			value = value[1 : len(value)-1]
		} else if strings.ContainsAny(value, "'\"") {
			value = ""
		}
		if !strings.Contains(value, "\\") {
			inv.recordDefault(name, at, "Dockerfile", value)
		}
		if legacy || instruction == "ARG" {
			break
		}
	}
}

type interpolation struct {
	name      string
	value     string
	start     int
	end       int
	defaulted bool
	alternate bool
}

func interpolations(value string, docker bool) []interpolation {
	type expansion struct {
		ref       int
		fallback  int
		alternate bool
	}
	var refs []interpolation
	var expansions []expansion
	for i := 0; i < len(value); i++ {
		if docker && value[i] == '\\' {
			i++
			continue
		}
		if docker && value[i] == '\'' {
			if end := strings.IndexByte(value[i+1:], '\''); end >= 0 {
				i += end + 1
				continue
			}
		}
		if value[i] == '}' && len(expansions) > 0 {
			last := expansions[len(expansions)-1]
			expansions = expansions[:len(expansions)-1]
			if last.ref >= 0 {
				refs[last.ref].end = i + 1
				if last.fallback >= 0 {
					refs[last.ref].value = value[last.fallback:i]
				}
			}
			continue
		}
		if value[i] != '$' || i+1 == len(value) {
			continue
		}
		start := i
		i++
		switch value[i] {
		case '$':
			if i+1 < len(value) && value[i+1] == '{' {
				expansions = append(expansions, expansion{ref: -1})
				i++
			}
			continue
		case '{':
			nameStart := i + 1
			nameEnd := nameStart
			for nameEnd < len(value) && value[nameEnd] < 128 && value[nameEnd] != '$' && identifierPart(value[nameEnd]) {
				nameEnd++
			}
			name := value[nameStart:nameEnd]
			frame := expansion{ref: -1, fallback: -1}
			if validName(name) {
				switch {
				case strings.HasPrefix(value[nameEnd:], ":-"):
					frame.fallback = nameEnd + 2
				case strings.HasPrefix(value[nameEnd:], "-"):
					frame.fallback = nameEnd + 1
				case strings.HasPrefix(value[nameEnd:], ":+"):
					frame.fallback, frame.alternate = nameEnd+2, true
				case strings.HasPrefix(value[nameEnd:], "+"):
					frame.fallback, frame.alternate = nameEnd+1, true
				}
				if frame.fallback >= 0 || strings.HasPrefix(value[nameEnd:], "}") {
					frame.ref = len(refs)
					refs = append(refs, interpolation{
						name: name, start: start, defaulted: frame.fallback >= 0 && !frame.alternate, alternate: frame.alternate,
					})
					i = nameEnd - 1
					if frame.fallback >= 0 {
						i = frame.fallback - 1
					}
				}
			}
			expansions = append(expansions, frame)
		default:
			end := i
			for end < len(value) && value[end] < 128 && value[end] != '$' && identifierPart(value[end]) {
				end++
			}
			if validName(value[i:end]) {
				refs = append(refs, interpolation{name: value[i:end], start: start, end: end})
			}
			i = end - 1
		}
	}
	closed := refs[:0]
	for _, ref := range refs {
		if ref.end > ref.start {
			closed = append(closed, ref)
		}
	}
	return closed
}

type conditionalBranch struct {
	name      string
	parent    int
	defaulted bool
	alternate bool
}

type conditionalRead struct {
	at       location
	branches []conditionalBranch
}

func recordInterpolations(inv *inventory, at location, refs []interpolation) {
	for i := 0; i < len(refs); {
		ref := refs[i]
		if !ref.defaulted && !ref.alternate {
			inv.reference(at.file, at.line, ref.name)
			i++
			continue
		}
		inv.optional[ref.name] = append(inv.optional[ref.name], at)
		end := i + 1
		for end < len(refs) && refs[end].start < ref.end {
			key := refs[end].name
			inv.optional[key] = append(inv.optional[key], at)
			end++
		}
		if ref.defaulted && end > i+1 {
			var branches []conditionalBranch
			var enclosing []int
			for j := i; j < end; j++ {
				for len(enclosing) > 0 && refs[enclosing[len(enclosing)-1]].end <= refs[j].start {
					enclosing = enclosing[:len(enclosing)-1]
				}
				parent := -1
				if len(enclosing) > 0 {
					parent = enclosing[len(enclosing)-1] - i
				}
				branch := refs[j]
				branches = append(branches, conditionalBranch{branch.name, parent, branch.defaulted, branch.alternate})
				enclosing = append(enclosing, j)
			}
			inv.conditionalReads = append(inv.conditionalReads, conditionalRead{at, branches})
		}
		i = end
	}
}

// Resolve references without mutating the parsed document. The budget counts
// visits and copied merge entries, and is shared by every document in a file.
type yamlResolver struct {
	active     map[*yaml.Node]bool
	remaining  int
	incomplete bool
}

func (r *yamlResolver) take() bool {
	if r.remaining == 0 {
		r.incomplete = true
		return false
	}
	r.remaining--
	return true
}

func (r *yamlResolver) resolve(node *yaml.Node, depth int) *yaml.Node {
	if !r.take() || node == nil || depth > 128 || r.active[node] {
		r.incomplete = true
		return nil
	}
	r.active[node] = true
	defer delete(r.active, node)
	if node.Kind == yaml.AliasNode {
		return r.resolve(node.Alias, depth+1)
	}
	resolved := *node
	resolved.Content = nil
	if node.Kind != yaml.MappingNode {
		for i, child := range node.Content {
			if replacement := r.resolve(child, depth+1); replacement != nil {
				resolved.Content = append(resolved.Content, replacement)
			}
			if r.remaining == 0 && i+1 < len(node.Content) {
				r.incomplete = true
				break
			}
		}
		return &resolved
	}
	indices := make(map[string]int)
	add := func(key, value *yaml.Node, explicit bool) {
		if key.Kind != yaml.ScalarNode {
			r.incomplete = true
			return
		}
		id := key.Tag + "\x00" + key.Value
		if i, ok := indices[id]; ok {
			if explicit {
				resolved.Content[i], resolved.Content[i+1] = key, value
			}
			return
		}
		indices[id] = len(resolved.Content)
		resolved.Content = append(resolved.Content, key, value)
	}
	var merges []*yaml.Node
	mapping(node, func(key, value *yaml.Node) {
		if r.remaining == 0 {
			r.incomplete = true
			return
		}
		if key.Tag == "!!merge" {
			merges = append(merges, value)
			return
		}
		resolvedKey, resolvedValue := r.resolve(key, depth+1), r.resolve(value, depth+1)
		if resolvedKey != nil && resolvedValue != nil {
			add(resolvedKey, resolvedValue, true)
		}
	})
	merge := func(value *yaml.Node) {
		if value.Kind != yaml.MappingNode {
			r.incomplete = true
			return
		}
		for i := 0; i+1 < len(value.Content); i += 2 {
			if !r.take() {
				break
			}
			add(value.Content[i], value.Content[i+1], false)
		}
	}
	for _, value := range merges {
		resolvedMerge := r.resolve(value, depth+1)
		if resolvedMerge == nil {
			continue
		}
		if resolvedMerge.Kind == yaml.SequenceNode {
			for _, item := range resolvedMerge.Content {
				merge(item)
			}
		} else {
			merge(resolvedMerge)
		}
	}
	return &resolved
}

func mapping(node *yaml.Node, visit func(*yaml.Node, *yaml.Node)) {
	if node == nil || node.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		visit(node.Content[i], node.Content[i+1])
	}
}

func property(node *yaml.Node, name string) *yaml.Node {
	var result *yaml.Node
	mapping(node, func(key, value *yaml.Node) {
		if key.Value == name {
			result = value
		}
	})
	return result
}

func scanCompose(inv *inventory, file string, root *yaml.Node) {
	mapping(property(root, "services"), func(_, service *yaml.Node) {
		env := property(service, "environment")
		if env == nil {
			return
		}
		assignment := func(name, value string, exists bool, line int) {
			if !validName(name) {
				return
			}
			at := location{file, line}
			if !exists {
				inv.reference(file, line, name)
				return
			}
			refs := interpolations(value, false)
			recordInterpolations(inv, at, refs)
			for _, ref := range refs {
				if ref.start == 0 && ref.end == len(value) {
					if !ref.defaulted && !ref.alternate && ref.name == name {
						return
					}
					if ref.defaulted {
						inv.recordDefault(name, at, "Compose", ref.value)
					}
				}
			}
			inv.define(name, at)
			inv.recordDefault(name, at, "Compose", value)
		}
		mapping(env, func(key, value *yaml.Node) {
			if value.Kind == yaml.ScalarNode {
				assignment(key.Value, value.Value, value.Tag != "!!null", key.Line)
			} else {
				inv.dynamic = true
			}
		})
		if env.Kind == yaml.SequenceNode {
			for _, item := range env.Content {
				if item.Kind == yaml.ScalarNode {
					name, value, assigned := strings.Cut(item.Value, "=")
					assignment(name, value, assigned, item.Line)
				} else {
					inv.dynamic = true
				}
			}
		} else if env.Kind != yaml.MappingNode {
			inv.dynamic = true
		}
	})
}

type ciReference struct {
	name      string
	namespace string
	scope     string
	at        location
}

var actionExpression = regexp.MustCompile(`(?s)\$\{\{(.*?)\}\}`)
var actionProperty = regexp.MustCompile(`(?:^|[^.\w])(secrets|vars|env)\.([A-Za-z_][A-Za-z0-9_]*)\b`)
var actionString = regexp.MustCompile(`'(?:[^']|'')*'`)

func scanWorkflow(inv *inventory, file string, root *yaml.Node) {
	extend := func(env *yaml.Node, inherited map[string]bool) map[string]bool {
		visible := make(map[string]bool)
		for name := range inherited {
			visible[name] = true
		}
		mapping(env, func(key, _ *yaml.Node) { visible[key.Value] = true })
		return visible
	}
	var inspect func(*yaml.Node, string, map[string]bool)
	inspect = func(node *yaml.Node, scope string, visible map[string]bool) {
		if node.Kind == yaml.ScalarNode {
			for _, expression := range actionExpression.FindAllStringSubmatchIndex(node.Value, -1) {
				body := actionString.ReplaceAllString(node.Value[expression[2]:expression[3]], " ")
				for _, occurrence := range actionProperty.FindAllStringSubmatch(body, -1) {
					namespace, name := occurrence[1], occurrence[2]
					if namespace == "secrets" && name == "GITHUB_TOKEN" ||
						namespace == "env" && (visible[name] || strings.HasPrefix(name, "GITHUB_") || strings.HasPrefix(name, "RUNNER_")) {
						continue
					}
					line := node.Line
					if node.Style == yaml.LiteralStyle {
						line += 1 + strings.Count(node.Value[:expression[0]], "\n")
					}
					if namespace != "env" {
						inv.optional[name] = append(inv.optional[name], location{file, line})
					}
					inv.ciReads = append(inv.ciReads, ciReference{name, namespace, scope, location{file, line}})
				}
			}
		}
		for _, child := range node.Content {
			inspect(child, scope, visible)
		}
	}
	fields := func(node *yaml.Node, scope, skip string, outer, visible map[string]bool) {
		mapping(node, func(key, value *yaml.Node) {
			switch key.Value {
			case skip:
				return
			case "env":
				inspect(value, scope, outer)
			default:
				inspect(value, scope, visible)
			}
		})
	}
	workflow := extend(property(root, "env"), nil)
	fields(root, "workflow", "jobs", nil, workflow)
	mapping(property(root, "jobs"), func(key, job *yaml.Node) {
		scope := fmt.Sprintf("job at line %d", key.Line)
		visible := extend(property(job, "env"), workflow)
		fields(job, scope, "steps", workflow, visible)
		if steps := property(job, "steps"); steps != nil && steps.Kind == yaml.SequenceNode {
			for _, step := range steps.Content {
				stepScope := fmt.Sprintf("%s, step at line %d", scope, step.Line)
				fields(step, stepScope, "", visible, extend(property(step, "env"), visible))
			}
		}
	})
}
