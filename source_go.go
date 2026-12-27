package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
)

func scanGo(inv *inventory, file string, data []byte) {
	positions := token.NewFileSet()
	source, err := parser.ParseFile(positions, file, data, parser.AllErrors|parser.ParseComments)
	if err != nil {
		inv.dynamic = true
		inv.incomplete = append(inv.incomplete, file)
	}
	if source == nil {
		return
	}
	for _, group := range source.Comments {
		for _, comment := range group.List {
			if strings.HasPrefix(comment.Text, "//") {
				position := positions.PositionFor(comment.Pos(), false)
				lineStart := bytes.LastIndexByte(data[:position.Offset], '\n') + 1
				standalone := len(bytes.TrimSpace(data[lineStart:position.Offset])) == 0
				inv.addIgnore(file, position.Line, comment.Text[2:], standalone)
			}
		}
	}
	osNames := make(map[string]bool)
	for _, spec := range source.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		if path != "os" {
			continue
		}
		switch {
		case spec.Name == nil:
			osNames["os"] = true
		case spec.Name.Name == ".":
			inv.dynamic = true
		case spec.Name.Name != "_":
			osNames[spec.Name.Name] = true
		}
	}
	called := make(map[*ast.SelectorExpr]*ast.CallExpr)
	ast.Inspect(source, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			if selector, ok := ast.Unparen(node.Fun).(*ast.SelectorExpr); ok {
				called[selector] = node
			}
		case *ast.SelectorExpr:
			pkg, ok := node.X.(*ast.Ident)
			if !ok || pkg.Obj != nil || !osNames[pkg.Name] {
				break
			}
			switch node.Sel.Name {
			case "Environ", "ExpandEnv":
				inv.dynamic = true
			case "Getenv", "LookupEnv":
				call := called[node]
				if call == nil || len(call.Args) != 1 {
					inv.dynamic = true
					break
				}
				literal, ok := ast.Unparen(call.Args[0]).(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					inv.dynamic = true
					break
				}
				key, _ := strconv.Unquote(literal.Value)
				inv.reference(file, positions.PositionFor(node.Pos(), false).Line, key)
			}
		}
		return true
	})
}
