package handler

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"printflow-go/internal/pricing"
)

// PR #283 evaluation follow-up: pricing.ErrOverflow must surface as the
// too-large message, never as the negative-profit / bad-offset messages
// (misleading if overflow ever becomes reachable past the handler caps).
func TestPricingErrMsgMapsOverflowToTooLarge(t *testing.T) {
	if got := pricingErrMsg(pricing.ErrOverflow, "fallback"); got != tooLargeMsg {
		t.Errorf("ErrOverflow mapped to %q, want tooLargeMsg", got)
	}
	if got := pricingErrMsg(fmt.Errorf("wrap: %w", pricing.ErrOverflow), "fallback"); got != tooLargeMsg {
		t.Errorf("wrapped ErrOverflow mapped to %q, want tooLargeMsg", got)
	}
	if got := pricingErrMsg(errors.New("negative profit"), "fallback"); got != "fallback" {
		t.Errorf("other error mapped to %q, want fallback", got)
	}
}

// Structural guard (PR #287/#288 evaluation follow-up): every
// pricing.Total / pricing.OffsetCost call site in this package must route
// its own error variable through pricingErrMsg in the same function, so a
// future call site cannot silently resurrect the misleading overflow
// message. Per-call-site AST check across all package files — a text count
// in one file could be balanced by an unrelated pricingErrMsg line and
// missed call sites in other files. End-to-end overflow is unreachable
// past the handler caps, so this pins the wiring the unit test cannot.
//
// Known limits (PR #291 evaluation): the check is structural, not
// path-sensitive — a pricingErrMsg call inside one branch satisfies it
// even if another path skips it. Conversely, the per-assignment position
// window can reject legitimate code that reassigns the same error name in
// a nested block between the pricing call and its routing; rename the
// inner variable if this guard fires on such a shape.
func TestPricingCallSitesRouteThroughPricingErrMsg(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	verified := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			// Positions where each error variable is routed through
			// pricingErrMsg, and positions where it is (re)assigned.
			// Name alone is not enough: a second pricing call reusing
			// the same error variable name must route THAT assignment,
			// not ride on an earlier pricingErrMsg(err, ...) (PR #290
			// evaluation residual hole).
			routedAt := map[string][]token.Pos{}
			assignedAt := map[string][]token.Pos{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.CallExpr:
					if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "pricingErrMsg" && len(node.Args) > 0 {
						if arg, ok := node.Args[0].(*ast.Ident); ok {
							routedAt[arg.Name] = append(routedAt[arg.Name], node.Pos())
						}
					}
				case *ast.AssignStmt:
					for _, lhs := range node.Lhs {
						if id, ok := lhs.(*ast.Ident); ok {
							assignedAt[id.Name] = append(assignedAt[id.Name], node.Pos())
						}
					}
				}
				return true
			})
			// routedAfter reports whether errVar is routed through
			// pricingErrMsg after assignPos but before errVar is
			// reassigned (which would overwrite this call's error).
			routedAfter := func(errVar string, assignPos token.Pos) bool {
				next := fn.Body.End()
				for _, pos := range assignedAt[errVar] {
					if pos > assignPos && pos < next {
						next = pos
					}
				}
				for _, pos := range routedAt[errVar] {
					if pos > assignPos && pos < next {
						return true
					}
				}
				return false
			}
			// Count EVERY pricing.Total/OffsetCost call in the function,
			// wherever it sits (return, argument, nested expression):
			// the assignment check below only verifies plain assignments,
			// so any call outside one must surface as unverified.
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok &&
					(sel.Sel.Name == "Total" || sel.Sel.Name == "OffsetCost") {
					if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "pricing" {
						calls++
					}
				}
				return true
			})
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				assign, ok := n.(*ast.AssignStmt)
				if !ok {
					return true
				}
				for i, rhs := range assign.Rhs {
					call, ok := rhs.(*ast.CallExpr)
					if !ok {
						continue
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || (sel.Sel.Name != "Total" && sel.Sel.Name != "OffsetCost") {
						continue
					}
					if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "pricing" {
						continue
					}
					// pricing.Total returns (…, err) last; OffsetCost
					// returns (breakdown, err). Error is the last LHS
					// for a single-call assignment.
					if len(assign.Rhs) != 1 || len(assign.Lhs) == 0 {
						t.Errorf("%s: pricing.%s call in %s is not a plain assignment; route its error through pricingErrMsg", name, sel.Sel.Name, fn.Name.Name)
						continue
					}
					_ = i
					errVar, ok := assign.Lhs[len(assign.Lhs)-1].(*ast.Ident)
					if !ok || errVar.Name == "_" || !routedAfter(errVar.Name, assign.Pos()) {
						t.Errorf("%s: pricing.%s call in %s does not route its error through pricingErrMsg", name, sel.Sel.Name, fn.Name.Name)
					} else {
						verified++
					}
				}
				return true
			})
		}
	}
	if calls == 0 {
		t.Error("no pricing.Total/OffsetCost call sites found; guard is vacuous")
	}
	if verified != calls {
		t.Errorf("only %d of %d pricing.Total/OffsetCost call sites verified routed through pricingErrMsg; a call in a return/argument/nested expression escapes the assignment check", verified, calls)
	}
}
