package quackjs

import "math"

// dispatchKey keys specialized function bodies using exact float64 bit patterns
// so -0.0 and +0.0 stay distinct (unlike Go map[float64]).
type dispatchKey struct {
	fn         *functionExpr
	firstBits  uint64
	secondBits uint64
}

func makeDispatchKey(fn *functionExpr, first, second float64) dispatchKey {
	return dispatchKey{
		fn:         fn,
		firstBits:  math.Float64bits(first),
		secondBits: math.Float64bits(second),
	}
}

func specialize(code *functionExpr, first, second float64, rt *jsRuntime) *blockStmt {
	if code.usesArguments {
		return code.body
	}
	written := make(map[string]struct{})
	initialized := make(map[string]int)
	pending := []syntaxNode{code.body}
	for len(pending) > 0 {
		node := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		rt.tick(1)
		switch n := node.(type) {
		case *binaryExpr:
			if _, isAssign := assignmentOperators[n.op]; isAssign {
				if id, ok := n.left.(*idExpr); ok {
					written[id.name] = struct{}{}
				}
			}
		case *updateExpr:
			if id, ok := n.target.(*idExpr); ok {
				written[id.name] = struct{}{}
			}
		case *varsStmt:
			for _, it := range n.items {
				if it.init != nil {
					initialized[it.name]++
				}
			}
		case *tryStmt:
			if n.hasCatch {
				written[n.catchName] = struct{}{}
			}
		}
		syntaxChildren(node, func(ch syntaxNode) {
			pending = append(pending, ch)
		})
	}
	paramSet := make(map[string]struct{}, len(code.params))
	for _, p := range code.params {
		paramSet[p] = struct{}{}
	}
	for name, cnt := range initialized {
		if _, inP := paramSet[name]; cnt > 1 || inP {
			written[name] = struct{}{}
		}
	}
	if code.hasName {
		written[code.name] = struct{}{}
	}
	constants := make(map[string]*litExpr)
	lastIndexOf := func(s string) int {
		for i := len(code.params) - 1; i >= 0; i-- {
			if code.params[i] == s {
				return i
			}
		}
		return -1
	}
	if len(code.params) > 0 {
		p0 := code.params[0]
		if _, w := written[p0]; !w && lastIndexOf(p0) == 0 {
			constants[p0] = litNum(first)
		}
	}
	if len(code.params) > 1 {
		p1 := code.params[1]
		if _, w := written[p1]; !w && lastIndexOf(p1) == 1 {
			constants[p1] = litNum(second)
		}
	}

	calculate := func(e exprNode) (res exprNode) {
		defer func() {
			if rec := recover(); rec != nil {
				switch rec.(type) {
				case *UnsupportedPlayerError, *jsThrown:
					res = e
				default:
					panic(rec)
				}
			}
		}()
		val := rt.expression(e, nil)
		if b, ok := e.(*binaryExpr); ok && b.op == "+" {
			if _, isStr := val.(jsString); isStr {
				return e
			}
		}
		return &litExpr{value: val}
	}

	var fold func(exprNode) exprNode
	fold = func(expr exprNode) exprNode {
		rt.tick(1)
		switch e := expr.(type) {
		case *idExpr:
			if c, ok := constants[e.name]; ok {
				return c
			}
			return e
		case *unaryExpr:
			child := fold(e.expr)
			if _, isLit := child.(*litExpr); isLit {
				switch e.op {
				case "!", "~", "+", "-", "void", "typeof":
					return calculate(&unaryExpr{op: e.op, expr: child})
				}
			}
			return &unaryExpr{op: e.op, expr: child}
		case *binaryExpr:
			left := fold(e.left)
			if lit, ok := left.(*litExpr); ok {
				if e.op == "&&" {
					if jsTruth(lit.value) {
						return fold(e.right)
					}
					return lit
				}
				if e.op == "||" {
					if jsTruth(lit.value) {
						return lit
					}
					return fold(e.right)
				}
				if e.op == "??" {
					if lit.value == jsNull || lit.value == jsUndefined {
						return fold(e.right)
					}
					return lit
				}
			}
			right := fold(e.right)
			bin := &binaryExpr{op: e.op, left: left, right: right}
			_, lLit := left.(*litExpr)
			_, rLit := right.(*litExpr)
			_, isAssign := assignmentOperators[e.op]
			if lLit && rLit && !isAssign {
				return calculate(bin)
			}
			return bin
		case *conditionalExpr:
			test := fold(e.test)
			if lit, ok := test.(*litExpr); ok {
				if jsTruth(lit.value) {
					return fold(e.yes)
				}
				return fold(e.no)
			}
			return &conditionalExpr{test: test, yes: fold(e.yes), no: fold(e.no)}
		case *memberExpr:
			return &memberExpr{target: fold(e.target), key: fold(e.key)}
		case *callExpr:
			fn := fold(e.fn)
			callee := fn
			_, origMember := e.fn.(*memberExpr)
			_, foldedMember := fn.(*memberExpr)
			if !origMember && foldedMember {
				callee = &binaryExpr{op: ",", left: litNum(0), right: fn}
			}
			args := make([]exprNode, len(e.args))
			for i, a := range e.args {
				args[i] = fold(a)
			}
			return &callExpr{fn: callee, args: args, construct: e.construct}
		case *updateExpr:
			return &updateExpr{op: e.op, target: fold(e.target), prefix: e.prefix}
		case *arrayExpr:
			items := make([]exprNode, len(e.items))
			for i, it := range e.items {
				items[i] = fold(it)
			}
			return &arrayExpr{items: items}
		case *objectExpr:
			items := make([]objProp, len(e.items))
			for i, it := range e.items {
				items[i] = objProp{key: it.key, val: fold(it.val)}
			}
			return &objectExpr{items: items}
		default:
			return expr
		}
	}

	var prefix []*varsStmt
	for _, s := range code.body.statements {
		vs, ok := s.(*varsStmt)
		if !ok {
			break
		}
		items := make([]varDecl, len(vs.items))
		for i, it := range vs.items {
			var val exprNode
			if it.init != nil {
				val = fold(it.init)
			}
			if _, w := written[it.name]; !w {
				if lit, isLit := val.(*litExpr); isLit {
					switch lit.value.(type) {
					case jsNumber, jsBoolean:
						constants[it.name] = lit
					}
				}
			}
			items[i] = varDecl{name: it.name, init: val}
		}
		prefix = append(prefix, &varsStmt{items: items})
	}

	var foldStmt func(stmtNode) stmtNode
	foldStmt = func(stmt stmtNode) stmtNode {
		switch s := stmt.(type) {
		case *blockStmt:
			out := make([]stmtNode, len(s.statements))
			for i, c := range s.statements {
				out[i] = foldStmt(c)
			}
			return &blockStmt{statements: out}
		case *expressionStmt:
			return &expressionStmt{expr: fold(s.expr)}
		case *varsStmt:
			items := make([]varDecl, len(s.items))
			for i, it := range s.items {
				var v exprNode
				if it.init != nil {
					v = fold(it.init)
				}
				items[i] = varDecl{name: it.name, init: v}
			}
			return &varsStmt{items: items}
		case *ifStmt:
			test := fold(s.test)
			if lit, ok := test.(*litExpr); ok {
				if jsTruth(lit.value) {
					return foldStmt(s.yes)
				}
				if s.no != nil {
					return foldStmt(s.no)
				}
				return emptyStmt
			}
			var no stmtNode
			if s.no != nil {
				no = foldStmt(s.no)
			}
			return &ifStmt{test: test, yes: foldStmt(s.yes), no: no}
		case *returnStmt:
			var e exprNode
			if s.expr != nil {
				e = fold(s.expr)
			}
			return &returnStmt{expr: e}
		case *throwStmt:
			return &throwStmt{expr: fold(s.expr)}
		case *loopStmt:
			var init stmtNode
			if s.init != nil {
				init = foldStmt(s.init)
			}
			var test exprNode
			if s.test != nil {
				test = fold(s.test)
			}
			var update exprNode
			if s.update != nil {
				update = fold(s.update)
			}
			return &loopStmt{init: init, test: test, update: update, body: foldStmt(s.body), doFirst: s.doFirst}
		case *labelStmt:
			return &labelStmt{name: s.name, body: foldStmt(s.body)}
		case *tryStmt:
			var handler, finalizer stmtNode
			if s.handler != nil {
				handler = foldStmt(s.handler)
			}
			if s.finalizer != nil {
				finalizer = foldStmt(s.finalizer)
			}
			return &tryStmt{body: foldStmt(s.body), catchName: s.catchName, hasCatch: s.hasCatch, handler: handler, finalizer: finalizer}
		case *switchStmt:
			cases := make([]switchCase, len(s.cases))
			for i, c := range s.cases {
				var k exprNode
				if c.key != nil {
					k = fold(c.key)
				}
				stmts := make([]stmtNode, len(c.statements))
				for j, st := range c.statements {
					stmts[j] = foldStmt(st)
				}
				cases[i] = switchCase{key: k, statements: stmts}
			}
			return &switchStmt{expr: fold(s.expr), cases: cases}
		default:
			return stmt
		}
	}

	out := make([]stmtNode, len(code.body.statements))
	for i, s := range code.body.statements {
		if i < len(prefix) {
			out[i] = prefix[i]
		} else {
			out[i] = foldStmt(s)
		}
	}
	return &blockStmt{statements: out}
}

func syntaxChildren(node syntaxNode, child func(syntaxNode)) {
	switch n := node.(type) {
	case *unaryExpr:
		child(n.expr)
	case *binaryExpr:
		child(n.left)
		child(n.right)
	case *conditionalExpr:
		child(n.test)
		child(n.yes)
		child(n.no)
	case *memberExpr:
		child(n.target)
		child(n.key)
	case *callExpr:
		child(n.fn)
		for _, a := range n.args {
			child(a)
		}
	case *updateExpr:
		child(n.target)
	case *arrayExpr:
		for _, it := range n.items {
			child(it)
		}
	case *objectExpr:
		for _, it := range n.items {
			child(it.val)
		}
	case *functionExpr:
		child(n.body)
	case *blockStmt:
		for _, s := range n.statements {
			child(s)
		}
	case *expressionStmt:
		child(n.expr)
	case *varsStmt:
		for _, it := range n.items {
			if it.init != nil {
				child(it.init)
			}
		}
	case *ifStmt:
		child(n.test)
		child(n.yes)
		if n.no != nil {
			child(n.no)
		}
	case *returnStmt:
		if n.expr != nil {
			child(n.expr)
		}
	case *throwStmt:
		child(n.expr)
	case *loopStmt:
		if n.init != nil {
			child(n.init)
		}
		if n.test != nil {
			child(n.test)
		}
		if n.update != nil {
			child(n.update)
		}
		child(n.body)
	case *labelStmt:
		child(n.body)
	case *tryStmt:
		child(n.body)
		if n.handler != nil {
			child(n.handler)
		}
		if n.finalizer != nil {
			child(n.finalizer)
		}
	case *switchStmt:
		child(n.expr)
		for _, c := range n.cases {
			if c.key != nil {
				child(c.key)
			}
			for _, s := range c.statements {
				child(s)
			}
		}
	}
}
