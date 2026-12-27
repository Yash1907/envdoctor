package main

import (
	"bytes"
	"path/filepath"
	"strconv"
	"strings"

	sitter "github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars/javascript"
	"github.com/odvcencio/gotreesitter/grammars/python"
	"github.com/odvcencio/gotreesitter/grammars/tsx"
	"github.com/odvcencio/gotreesitter/grammars/typescript"
)

func identifierPart(b byte) bool {
	return b == '_' || b == '$' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b >= 128
}

type scriptBinding uint8

const (
	ordinaryBinding scriptBinding = iota
	jsEnvironment
	pythonOS
	pythonEnvironment
	pythonGetter
)

type scriptScope struct {
	parent   *scriptScope
	names    map[string]scriptBinding
	function bool
	class    bool
}

func (s *scriptScope) resolve(name string) (scriptBinding, bool) {
	for ; s != nil; s = s.parent {
		if binding, ok := s.names[name]; ok {
			return binding, true
		}
	}
	return ordinaryBinding, false
}

type scriptScan struct {
	inv        *inventory
	file       string
	source     []byte
	lang       *sitter.Language
	python     bool
	incomplete bool
}

func scanScript(inv *inventory, file string, source []byte) {
	s := scriptScan{inv: inv, file: file, source: source}
	switch filepath.Ext(file) {
	case ".py":
		s.lang, s.python = python.Language(), true
	case ".ts", ".mts", ".cts":
		s.lang = typescript.Language()
	case ".tsx":
		s.lang = tsx.Language()
	default:
		s.lang = javascript.Language()
	}
	tree, err := sitter.NewParser(s.lang).Parse(source)
	s.incomplete = err != nil || tree == nil
	if tree != nil {
		defer tree.Release()
		if root := tree.RootNode(); root != nil {
			s.incomplete = s.incomplete || root.HasError() || tree.ParseRuntime().Truncated
			scope := &scriptScope{names: make(map[string]scriptBinding), function: true}
			if s.python {
				scope.names["os"] = pythonOS
			} else {
				s.predeclare(root, scope)
			}
			s.collectComments(root)
			s.walk(root, scope, false)
		} else {
			s.incomplete = true
		}
	}
	if s.incomplete {
		inv.dynamic = true
		inv.incomplete = append(inv.incomplete, file)
	}
}

func (s *scriptScan) kind(n *sitter.Node) string {
	if n == nil {
		return ""
	}
	return n.Type(s.lang)
}

func (s *scriptScan) field(n *sitter.Node, name string) *sitter.Node {
	if n == nil {
		return nil
	}
	return n.ChildByFieldName(name, s.lang)
}

func (s *scriptScan) text(n *sitter.Node) string {
	if n == nil {
		return ""
	}
	return string(s.source[n.StartByte():n.EndByte()])
}

func eachScriptChild(n *sitter.Node, visit func(*sitter.Node)) {
	if n != nil {
		for i := 0; i < n.NamedChildCount(); i++ {
			visit(n.NamedChild(i))
		}
	}
}

func (s *scriptScan) reference(n *sitter.Node, key string) {
	s.inv.reference(s.file, int(n.StartPoint().Row)+1, key)
}

func (s *scriptScan) dynamic(n *sitter.Node) {
	s.inv.dynamic = true
	if s.python {
		for ; n != nil; n = n.Parent() {
			if s.kind(n) == "interpolation" {
				s.incomplete = true
				break
			}
		}
	}
}

func (s *scriptScan) literal(n *sitter.Node) string {
	n = s.unwrap(n)
	switch s.kind(n) {
	case "string":
		for i := 0; i < n.NamedChildCount(); i++ {
			if s.kind(n.NamedChild(i)) == "interpolation" {
				return ""
			}
		}
		raw := s.text(n)
		if s.python {
			i := strings.IndexAny(raw, "'\"")
			if i < 0 || strings.ContainsAny(raw[:i], "bBfF") {
				return ""
			}
			prefix := raw[:i]
			raw = raw[i:]
			if len(raw) >= 6 && raw[0] == raw[1] && raw[0] == raw[2] {
				raw = raw[2 : len(raw)-2]
			}
			if len(raw) >= 2 && strings.ContainsAny(prefix, "rR") {
				return raw[1 : len(raw)-1]
			}
		}
		return scriptUnquote(raw)
	case "template_string":
		raw := s.text(n)
		if !strings.Contains(raw, "$"+"{") {
			return scriptUnquote(raw)
		}
	case "concatenated_string":
		var key strings.Builder
		for i := 0; i < n.NamedChildCount(); i++ {
			part := s.literal(n.NamedChild(i))
			if part == "" {
				return ""
			}
			key.WriteString(part)
		}
		return key.String()
	}
	return ""
}

func scriptUnquote(raw string) string {
	if len(raw) < 2 {
		return ""
	}
	body := raw[1 : len(raw)-1]
	if !strings.Contains(body, "\\") {
		return body
	}
	var key strings.Builder
	for body != "" {
		char, _, rest, err := strconv.UnquoteChar(body, raw[0])
		if err != nil {
			return ""
		}
		key.WriteRune(char)
		body = rest
	}
	return key.String()
}

func (s *scriptScan) unwrap(n *sitter.Node) *sitter.Node {
	for {
		switch s.kind(n) {
		case "parenthesized_expression", "as_expression", "satisfies_expression", "non_null_expression":
			var child *sitter.Node
			eachScriptChild(n, func(part *sitter.Node) {
				if child == nil && s.kind(part) != "comment" {
					child = part
				}
			})
			n = child
		default:
			return n
		}
	}
}

func (s *scriptScan) binding(n *sitter.Node, scope *scriptScope) scriptBinding {
	n = s.unwrap(n)
	switch s.kind(n) {
	case "identifier":
		binding, _ := scope.resolve(s.text(n))
		return binding
	case "attribute":
		if s.binding(s.field(n, "object"), scope) == pythonOS {
			switch s.text(s.field(n, "attribute")) {
			case "getenv":
				return pythonGetter
			case "environ":
				return pythonEnvironment
			}
		}
	case "member_expression", "subscript_expression":
		object := s.unwrap(s.field(n, "object"))
		if s.jsProperty(n) == "env" && (s.isProcess(object, scope) || s.kind(object) == "meta_property") {
			// meta_property also represents new.target. Only import.meta is an env source.
			if s.kind(object) != "meta_property" || strings.HasPrefix(s.text(object), "import") {
				return jsEnvironment
			}
		}
	}
	return ordinaryBinding
}

func (s *scriptScan) jsProperty(n *sitter.Node) string {
	if s.kind(n) == "subscript_expression" {
		return s.literal(s.field(n, "index"))
	}
	return s.text(s.field(n, "property"))
}

func (s *scriptScan) isProcess(n *sitter.Node, scope *scriptScope) bool {
	if s.kind(n) == "identifier" && s.text(n) == "process" {
		_, shadowed := scope.resolve("process")
		return !shadowed
	}
	if s.kind(n) == "member_expression" || s.kind(n) == "subscript_expression" {
		object := s.unwrap(s.field(n, "object"))
		base := s.text(object)
		_, shadowed := scope.resolve(base)
		return !shadowed && s.kind(object) == "identifier" && (base == "global" || base == "globalThis") && s.jsProperty(n) == "process"
	}
	return false
}

func (s *scriptScan) comment(n *sitter.Node) {
	raw := s.text(n)
	if strings.HasPrefix(raw, "//") {
		raw = raw[2:]
	} else if strings.HasPrefix(raw, "#") {
		raw = raw[1:]
	} else {
		return
	}
	before := s.source[:n.StartByte()]
	start := bytes.LastIndexByte(before, '\n') + 1
	s.inv.addIgnore(s.file, int(n.StartPoint().Row)+1, raw, len(bytes.TrimSpace(before[start:])) == 0)
}

func (s *scriptScan) collectComments(n *sitter.Node) {
	if s.kind(n) == "comment" {
		s.comment(n)
		return
	}
	eachScriptChild(n, s.collectComments)
}

func (s *scriptScan) function(n *sitter.Node) bool {
	switch s.kind(n) {
	case "function_declaration", "generator_function_declaration", "function_expression",
		"generator_function", "arrow_function", "method_definition", "function_definition", "lambda":
		return true
	}
	return false
}

func (s *scriptScan) block(n *sitter.Node) bool {
	switch s.kind(n) {
	case "statement_block", "for_statement", "for_in_statement", "switch_body", "catch_clause":
		return !s.python
	case "class_definition":
		return true
	}
	return false
}

// names walks only binding positions. Computed keys and default expressions
// are evaluated separately as reads.
func (s *scriptScan) names(n *sitter.Node, visit func(string)) {
	switch s.kind(n) {
	case "identifier", "shorthand_property_identifier_pattern":
		visit(s.text(n))
	case "assignment_pattern", "object_assignment_pattern", "assignment", "augmented_assignment":
		s.names(s.field(n, "left"), visit)
	case "pair_pattern":
		s.names(s.field(n, "value"), visit)
	case "default_parameter", "typed_default_parameter":
		s.names(s.field(n, "name"), visit)
	case "required_parameter", "optional_parameter":
		pattern := s.field(n, "pattern")
		if pattern == nil {
			pattern = s.field(n, "name")
		}
		s.names(pattern, visit)
	case "typed_parameter":
		s.names(n.NamedChild(0), visit)
	case "as_pattern":
		s.names(s.field(n, "alias"), visit)
	case "formal_parameters", "parameters", "lambda_parameters", "array_pattern", "object_pattern",
		"rest_pattern", "pattern_list", "tuple_pattern", "list_pattern", "list_splat_pattern",
		"dictionary_splat_pattern", "as_pattern_target", "parenthesized_expression":
		eachScriptChild(n, func(child *sitter.Node) { s.names(child, visit) })
	}
}

func (s *scriptScan) bindNames(n *sitter.Node, scope *scriptScope) {
	s.names(n, func(name string) { scope.names[name] = ordinaryBinding })
}

func (s *scriptScan) predeclare(root *sitter.Node, scope *scriptScope) {
	var inspect func(*sitter.Node, bool)
	inspect = func(n *sitter.Node, nestedBlock bool) {
		kind := s.kind(n)
		if n != root {
			switch kind {
			case "function_declaration", "generator_function_declaration", "class_declaration":
				if !nestedBlock {
					s.bindNames(s.field(n, "name"), scope)
				}
				return
			case "function_definition", "class_definition":
				s.bindNames(s.field(n, "name"), scope)
				return
			}
			if s.function(n) {
				return
			}
			if s.block(n) {
				if !scope.function {
					return
				}
				nestedBlock = true
			}
		}
		switch kind {
		case "variable_declarator":
			isVar := s.kind(n.Parent()) == "variable_declaration"
			if isVar && scope.function || !isVar && !nestedBlock {
				s.bindNames(s.field(n, "name"), scope)
			}
		case "import_statement", "import_from_statement":
			if !nestedBlock {
				if s.python {
					s.pythonImports(n, func(name string, _ scriptBinding) { scope.names[name] = ordinaryBinding })
				} else {
					s.jsImports(n, scope)
				}
			}
		case "assignment", "augmented_assignment", "for_statement":
			if s.python {
				s.bindNames(s.field(n, "left"), scope)
			}
		case "as_pattern":
			if s.python {
				s.bindNames(n, scope)
			}
		}
		eachScriptChild(n, func(child *sitter.Node) { inspect(child, nestedBlock) })
	}
	if root != nil {
		inspect(root, false)
	}
}

func (s *scriptScan) jsImports(n *sitter.Node, scope *scriptScope) {
	var bind func(*sitter.Node)
	bind = func(n *sitter.Node) {
		switch s.kind(n) {
		case "identifier":
			s.bindNames(n, scope)
		case "import_specifier":
			name := s.field(n, "alias")
			if name == nil {
				name = s.field(n, "name")
			}
			s.bindNames(name, scope)
		case "import_statement", "import_clause", "named_imports", "namespace_import", "import_require_clause":
			eachScriptChild(n, bind)
		}
	}
	bind(n)
}

func (s *scriptScan) pythonImports(n *sitter.Node, bind func(string, scriptBinding)) {
	module := s.field(n, "module_name")
	for i := 0; i < n.ChildCount(); i++ {
		if n.FieldNameForChild(i, s.lang) != "name" {
			continue
		}
		entry := n.Child(i)
		original := entry
		if s.kind(entry) == "aliased_import" {
			original = s.field(entry, "name")
			entry = s.field(entry, "alias")
		}
		name, _, _ := strings.Cut(s.text(entry), ".")
		if !validName(name) {
			continue
		}
		binding := ordinaryBinding
		switch {
		case module == nil && s.text(original) == "os":
			binding = pythonOS
		case s.text(module) == "os":
			switch s.text(original) {
			case "getenv":
				binding = pythonGetter
			case "environ":
				binding = pythonEnvironment
			}
		}
		bind(name, binding)
	}
}

func (s *scriptScan) assignName(name string, scope *scriptScope, binding scriptBinding) {
	for owner := scope; owner != nil; owner = owner.parent {
		if _, ok := owner.names[name]; ok {
			// A nested function may never run. Keep its assignments local to
			// the scan of that function.
			owner.names[name] = binding
			return
		}
		if owner.function {
			scope.names[name] = binding
			return
		}
	}
}

func (s *scriptScan) walkFunction(n *sitter.Node, outer *scriptScope) {
	name := s.field(n, "name")
	kind := s.kind(n)
	parent := outer
	if s.python && outer.class {
		parent = outer.parent
	}
	scope := &scriptScope{parent: parent, names: make(map[string]scriptBinding), function: true}
	if kind != "method_definition" {
		s.bindNames(name, scope)
	}
	params := s.field(n, "parameters")
	if params == nil {
		params = s.field(n, "parameter")
	}
	s.bindNames(params, scope)
	body := s.field(n, "body")
	s.predeclare(body, scope)
	eachScriptChild(n, func(child *sitter.Node) {
		switch child {
		case body:
			s.walk(child, scope, false)
		case params:
			// Python defaults and decorators resolve in the enclosing scope.
			paramScope := scope
			if s.python {
				paramScope = outer
			}
			s.walkParameters(child, paramScope)
		case name:
			if kind == "method_definition" && s.kind(child) == "computed_property_name" {
				s.walk(child, outer, false)
			}
		default:
			s.walk(child, outer, false)
		}
	})
	if kind == "function_definition" {
		s.bindNames(name, outer)
	}
}

func (s *scriptScan) walkParameters(n *sitter.Node, scope *scriptScope) {
	switch s.kind(n) {
	case "identifier", "type_annotation", "type":
		return
	case "parameters", "formal_parameters", "lambda_parameters":
		eachScriptChild(n, func(child *sitter.Node) { s.walkParameters(child, scope) })
	default:
		s.walk(n, scope, true)
	}
}

func (s *scriptScan) destructure(n *sitter.Node) {
	if s.kind(n) != "object_pattern" {
		s.dynamic(n)
		return
	}
	eachScriptChild(n, func(child *sitter.Node) {
		var key *sitter.Node
		switch s.kind(child) {
		case "shorthand_property_identifier_pattern":
			key = child
		case "object_assignment_pattern":
			key = s.field(child, "left")
		case "pair_pattern":
			key = s.field(child, "key")
		case "comment":
			return
		}
		switch s.kind(key) {
		case "property_identifier", "shorthand_property_identifier_pattern", "identifier":
			s.reference(key, s.text(key))
		case "string":
			s.reference(key, s.literal(key))
		case "computed_property_name":
			s.reference(key, s.literal(key.NamedChild(0)))
		default:
			s.dynamic(child)
		}
	})
}

func (s *scriptScan) writeAssignment(n *sitter.Node, scope *scriptScope) {
	target, value := s.field(n, "left"), s.field(n, "right")
	declaration := s.kind(n) == "variable_declarator"
	if declaration {
		target, value = s.field(n, "name"), s.field(n, "value")
	}
	binding := s.binding(value, scope)
	if binding != jsEnvironment {
		s.walk(value, scope, false)
	}
	if binding == jsEnvironment && s.kind(target) != "identifier" {
		s.destructure(target)
	}
	s.walk(target, scope, true)
	if declaration && s.kind(n.Parent()) != "variable_declaration" {
		s.bindNames(target, scope)
		if binding == jsEnvironment && s.kind(target) == "identifier" {
			scope.names[s.text(target)] = binding
		}
		return
	}
	s.names(target, func(name string) {
		if s.kind(target) != "identifier" {
			binding = ordinaryBinding
		}
		if s.python {
			scope.names[name] = ordinaryBinding
		} else {
			s.assignName(name, scope, binding)
		}
	})
}

func (s *scriptScan) walk(n *sitter.Node, scope *scriptScope, write bool) {
	if n == nil || n.IsMissing() {
		return
	}
	if s.function(n) {
		s.walkFunction(n, scope)
		return
	}
	kind := s.kind(n)
	if s.block(n) {
		outer := scope
		scope = &scriptScope{parent: outer, names: make(map[string]scriptBinding)}
		if kind == "class_definition" {
			scope.class = true
			s.bindNames(s.field(n, "name"), outer)
		}
		if kind == "catch_clause" {
			s.bindNames(s.field(n, "parameter"), scope)
		}
		if !s.python {
			s.predeclare(n, scope)
		}
	}
	switch kind {
	case "comment":
		return
	case "import_statement", "import_from_statement":
		if s.python {
			s.pythonImports(n, func(name string, binding scriptBinding) { scope.names[name] = binding })
		} else if source := s.literal(s.field(n, "source")); source == "process" || source == "node:process" {
			s.dynamic(n)
		}
		return
	case "variable_declarator", "assignment_expression", "assignment":
		s.writeAssignment(n, scope)
		return
	case "augmented_assignment", "augmented_assignment_expression", "update_expression":
		eachScriptChild(n, func(child *sitter.Node) { s.walk(child, scope, false) })
		target := s.field(n, "left")
		if target == nil {
			target = s.field(n, "argument")
		}
		if s.kind(target) == "identifier" {
			s.assignName(s.text(target), scope, ordinaryBinding)
		}
		return
	case "delete_statement":
		write = true
	case "unary_expression":
		write = s.text(s.field(n, "operator")) == "delete"
	case "assignment_pattern", "object_assignment_pattern":
		s.walk(s.field(n, "right"), scope, false)
		s.walk(s.field(n, "left"), scope, write)
		return
	case "pair_pattern":
		s.walk(s.field(n, "key"), scope, false)
		s.walk(s.field(n, "value"), scope, write)
		return
	case "default_parameter", "typed_default_parameter", "required_parameter", "optional_parameter":
		s.walk(s.field(n, "value"), scope, false)
		return
	case "member_expression", "subscript_expression", "subscript":
		if s.walkAccess(n, scope, write) {
			return
		}
		write = false
	case "attribute":
		if !write {
			switch s.binding(n, scope) {
			case pythonGetter, pythonEnvironment:
				s.dynamic(n)
				return
			}
		}
		write = false
	case "call", "call_expression":
		if s.walkCall(n, scope) {
			return
		}
		write = false
	case "identifier":
		if !write && s.binding(n, scope) > ordinaryBinding && s.binding(n, scope) != pythonOS {
			s.dynamic(n)
		}
		return
	case "type_annotation", "type_arguments", "type_parameters", "interface_declaration", "type_alias_declaration":
		return
	}
	eachScriptChild(n, func(child *sitter.Node) { s.walk(child, scope, write) })
}

func (s *scriptScan) walkAccess(n *sitter.Node, scope *scriptScope, write bool) bool {
	if s.binding(n, scope) == jsEnvironment {
		if !write {
			s.dynamic(n)
		}
		return true
	}
	if s.kind(n) == "subscript" {
		if s.binding(s.field(n, "value"), scope) != pythonEnvironment {
			return false
		}
		index := s.field(n, "subscript")
		if !write {
			s.referenceKey(n, index)
		}
		s.walk(index, scope, false)
		return true
	}
	if s.binding(s.field(n, "object"), scope) != jsEnvironment {
		return false
	}
	if !write {
		name := s.jsProperty(n)
		if validName(name) {
			s.reference(n, name)
		} else {
			s.dynamic(n)
		}
	}
	s.walk(s.field(n, "index"), scope, false)
	return true
}

func (s *scriptScan) referenceKey(n, key *sitter.Node) {
	if name := s.literal(key); validName(name) {
		s.reference(n, name)
	} else {
		s.dynamic(n)
	}
}

func (s *scriptScan) walkCall(n *sitter.Node, scope *scriptScope) bool {
	fn := s.unwrap(s.field(n, "function"))
	if !s.python {
		return false
	}
	if s.binding(fn, scope) != pythonGetter &&
		!(s.kind(fn) == "attribute" && s.text(s.field(fn, "attribute")) == "get" &&
			s.binding(s.field(fn, "object"), scope) == pythonEnvironment) {
		return false
	}
	args := s.field(n, "arguments")
	var key *sitter.Node
	eachScriptChild(args, func(arg *sitter.Node) {
		if s.kind(arg) == "comment" {
			return
		}
		if key == nil && s.kind(arg) != "keyword_argument" {
			key = arg
		} else if s.kind(arg) == "keyword_argument" && s.text(s.field(arg, "name")) == "key" {
			key = s.field(arg, "value")
		}
		s.walk(arg, scope, false)
	})
	s.referenceKey(n, key)
	return true
}
