package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"math/rand"
	"sort"
	"strings"
)

// Mutant is one textual splice of a source file: the bytes [Start, End) of the
// original are replaced by Text.
type Mutant struct {
	ID       int
	File     string
	Line     int
	Operator string
	Start    int
	End      int
	Text     string
}

// apply returns src with the mutation spliced in.
func (m Mutant) apply(src []byte) []byte {
	out := make([]byte, 0, len(src)+len(m.Text))
	out = append(out, src[:m.Start]...)
	out = append(out, m.Text...)
	return append(out, src[m.End:]...)
}

var flips = map[token.Token]struct{ op, name string }{
	token.EQL:  {"!=", "eq-flip"},
	token.NEQ:  {"==", "eq-flip"},
	token.LSS:  {"<=", "cmp-flip"},
	token.LEQ:  {"<", "cmp-flip"},
	token.GTR:  {">=", "cmp-flip"},
	token.GEQ:  {">", "cmp-flip"},
	token.LAND: {"||", "logic-flip"},
	token.LOR:  {"&&", "logic-flip"},
}

// mutants lists the mutants of one Go source file, in source order, with ids
// counted from 1. A source that does not parse has none.
func mutants(src []byte, file string) []Mutant {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	var out []Mutant
	add := func(pos, start, end token.Pos, op, text string) {
		out = append(out, Mutant{
			File: file, Line: fset.Position(pos).Line, Operator: op,
			Start: fset.Position(start).Offset, End: fset.Position(end).Offset, Text: text,
		})
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BinaryExpr:
			if fl, ok := flips[n.Op]; ok {
				add(n.OpPos, n.OpPos, n.OpPos+token.Pos(len(n.Op.String())), fl.name, fl.op)
			}
		case *ast.Ident:
			switch n.Name {
			case "true":
				add(n.Pos(), n.Pos(), n.End(), "bool-lit", "false")
			case "false":
				add(n.Pos(), n.Pos(), n.End(), "bool-lit", "true")
			}
		case *ast.IfStmt:
			if isErrCheck(n) && len(n.Body.List) == 1 {
				if _, ok := n.Body.List[0].(*ast.ReturnStmt); ok {
					add(n.Pos(), n.Body.Lbrace+1, n.Body.Rbrace, "drop-err-return", "")
				}
			}
		case *ast.FuncDecl:
			if text, ok := zeroReturn(n, src, fset); ok {
				add(n.Body.Lbrace, n.Body.Lbrace+1, n.Body.Lbrace+1, "zero-return", text)
			}
		}
		return true
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	for i := range out {
		out[i].ID = i + 1
	}
	return out
}

// isErrCheck reports whether s is `if err != nil {`, with no init statement.
func isErrCheck(s *ast.IfStmt) bool {
	if s.Init != nil {
		return false
	}
	b, ok := s.Cond.(*ast.BinaryExpr)
	if !ok || b.Op != token.NEQ {
		return false
	}
	x, ok1 := b.X.(*ast.Ident)
	y, ok2 := b.Y.(*ast.Ident)
	return ok1 && ok2 && x.Name == "err" && y.Name == "nil"
}

func zeroReturn(fn *ast.FuncDecl, src []byte, fset *token.FileSet) (string, bool) {
	if fn.Body == nil || fn.Type.Results == nil || len(fn.Type.Results.List) == 0 {
		return "", false
	}
	switch fn.Name.Name {
	case "init", "main", "TestMain":
		return "", false
	}
	var zeros []string
	for _, r := range fn.Type.Results.List {
		if len(r.Names) > 0 {
			return "", false
		}
		zeros = append(zeros, zeroOf(r.Type, src, fset))
	}
	return " return " + strings.Join(zeros, ", ") + "; ", true
}

func zeroOf(t ast.Expr, src []byte, fset *token.FileSet) string {
	switch t := t.(type) {
	case *ast.Ident:
		switch t.Name {
		case "string":
			return `""`
		case "bool":
			return "false"
		case "error", "any":
			return "nil"
		case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32",
			"uint64", "uintptr", "float32", "float64", "complex64", "complex128", "byte", "rune":
			return "0"
		}
	case *ast.StarExpr, *ast.MapType, *ast.ChanType, *ast.FuncType, *ast.InterfaceType:
		return "nil"
	case *ast.ArrayType:
		if t.Len == nil {
			return "nil"
		}
	}
	text := string(src[fset.Position(t.Pos()).Offset:fset.Position(t.End()).Offset])
	return "*new(" + text + ")"
}

// sample picks n mutants at random, seeded, and keeps them in id order. An n
// above the count gives all of them; an n of 0 or less gives none.
func sample(ms []Mutant, n int, seed int64) []Mutant {
	if n <= 0 {
		return nil
	}
	if n >= len(ms) {
		return append([]Mutant(nil), ms...)
	}
	idx := rand.New(rand.NewSource(seed)).Perm(len(ms))[:n]
	sort.Ints(idx)
	out := make([]Mutant, 0, n)
	for _, i := range idx {
		out = append(out, ms[i])
	}
	return out
}
