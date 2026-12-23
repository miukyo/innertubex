package quackjs

import (
	"sync"
)

// PlayerHints supplies optional externally known landmarks from a player configuration.
type PlayerHints struct {
	SignatureExpression string
	NClass              string
	SignatureTimestamp  int
}

type linearNSlot struct {
	once   sync.Once
	result linearNResult
}

// PlayerProgram is an immutable compiled YouTube player slice. Every invocation
// owns its globals, arrays, and execution budgets, so a single PlayerProgram is
// safe for concurrent calls from multiple goroutines.
type PlayerProgram struct {
	source             *sourceIndex
	signature          exprNode
	nPlan              *nTransformPlan
	parsed             map[string]exprNode
	templates          map[string]jsValue
	dates              map[string]float64
	dispatch           map[dispatchKey]*blockStmt
	globalCount        int
	signatureTimestamp *int
	linearPlans        [201]linearNSlot
}

// SignatureTimestamp returns the player's signature timestamp, or nil if unavailable.
func (p *PlayerProgram) SignatureTimestamp() *int {
	if p.signatureTimestamp == nil {
		return nil
	}
	v := *p.signatureTimestamp
	return &v
}

// Compile compiles a dispatcher/table-based player script without running browser
// initialization. Source is capped at 8 Mi UTF-16 units; challenges at 16,384 units.
func Compile(playerJS string, hints *PlayerHints) (prog *PlayerProgram, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			switch e := rec.(type) {
			case *UnsupportedPlayerError:
				prog = nil
				err = e
			case *jsThrown:
				msg := "JavaScript exception"
				if s, ok := e.value.(jsString); ok {
					lim := len(s.val)
					if lim > 160 {
						lim = 160
					}
					msg = u16ToUTF8(s.val[:lim])
				}
				prog = nil
				err = &UnsupportedPlayerError{Message: "Player initialization failed: " + msg}
			default:
				panic(rec)
			}
		}
	}()

	srcU16 := u16FromUTF8(playerJS)
	if len(srcU16) > 8*1024*1024 {
		unsupported("Player source limit exceeded")
	}
	var src *sourceIndex
	var derived PlayerHints
	if hints != nil {
		src = newSourceIndex(srcU16, hints.NClass, true)
		derived = *hints
	} else {
		src = newSourceIndex(srcU16, "", false)
		derived = *src.derivedHints
	}
	sigU16 := u16FromUTF8(derived.SignatureExpression)
	if len(sigU16) > 512 {
		unsupported("Signature expression limit exceeded")
	}
	signature := newParser(newLexer(sigU16, 0).tokens(), sigU16, src.compilationBudget).completeExpression()
	validateSignatureExpression(signature)

	discRT := newRuntime(src, nil, nil, nil, nil, true, 0, nil, src.compilationBudget)
	plan := discoverN(src, derived.NClass, discRT)
	rt := newRuntime(src, nil, nil, nil, nil, true, 0, nil, src.compilationBudget)
	plan.execute(rt, u16FromASCII("KdrqFlzJXl9EcCwlmEy"))
	sigResult := rt.expression(signature, map[string]jsValue{
		"INPUT": jsStrASCII("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"),
	})
	if _, ok := sigResult.(jsString); !ok {
		unsupported("Signature transform did not return a string")
	}

	parsed := make(map[string]exprNode, len(rt.definitions))
	for k, v := range rt.definitions {
		parsed[k] = v
	}
	initRT := newRuntime(src, nil, nil, nil, nil, false, 0, nil, nil)
	templates := make(map[string]jsValue)
	for name, expr := range parsed {
		if templateSafe(expr) {
			templates[name] = initRT.expression(expr, nil)
		}
	}
	dispatch := make(map[dispatchKey]*blockStmt, len(rt.specializedBodies))
	for k, v := range rt.specializedBodies {
		dispatch[k] = v
	}
	globals := make(map[string]int, len(parsed))
	idx := 0
	for k := range parsed {
		globals[k] = idx
		idx++
	}
	var pending []syntaxNode
	for _, v := range parsed {
		pending = append(pending, v)
	}
	pending = append(pending, signature, plan.function, plan.constructor, plan.setter)
	for _, v := range dispatch {
		pending = append(pending, v)
	}
	for len(pending) > 0 {
		node := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if id, ok := node.(*idExpr); ok && id.free {
			if slot, ok := globals[id.name]; ok {
				id.globalSlot = slot
			} else {
				id.globalSlot = -1
			}
		}
		syntaxChildren(node, func(ch syntaxNode) {
			pending = append(pending, ch)
		})
	}
	src.releaseCompileState()
	var sts *int
	if hints != nil {
		v := hints.SignatureTimestamp
		sts = &v
	} else {
		sts = src.signatureTimestamp()
	}
	dates := make(map[string]float64, len(rt.constantDates))
	for k, v := range rt.constantDates {
		dates[k] = v
	}
	return &PlayerProgram{
		source:             src,
		signature:          signature,
		nPlan:              plan,
		parsed:             parsed,
		templates:          templates,
		dates:              dates,
		dispatch:           dispatch,
		globalCount:        len(globals),
		signatureTimestamp: sts,
	}, nil
}

// DecipherSignature transforms an encrypted signature challenge string.
func (p *PlayerProgram) DecipherSignature(input string) (string, error) {
	u, err := p.decipherSignatureU16(u16FromUTF8(input))
	if err != nil {
		return "", err
	}
	return u16ToUTF8(u), nil
}

func (p *PlayerProgram) decipherSignatureU16(input u16str) (u16str, error) {
	return p.run(input, func(rt *jsRuntime) jsValue {
		return rt.expression(p.signature, map[string]jsValue{"INPUT": jsString{val: input}})
	})
}

// TransformN transforms an n-parameter challenge string.
func (p *PlayerProgram) TransformN(input string) (string, error) {
	u, err := p.transformNU16(u16FromUTF8(input))
	if err != nil {
		return "", err
	}
	return u16ToUTF8(u), nil
}

func (p *PlayerProgram) transformNU16(input u16str) (u16str, error) {
	if len(input) <= 200 {
		res := p.linearNResult(len(input))
		if res.plan != nil {
			if out, ok := res.plan.execute(input); ok {
				return out, nil
			}
		}
	}
	return p.transformNInterpretedU16(input)
}

func (p *PlayerProgram) transformNInterpretedU16(input u16str) (u16str, error) {
	return p.run(input, func(rt *jsRuntime) jsValue {
		return p.nPlan.execute(rt, input)
	})
}

func (p *PlayerProgram) linearNResult(length int) linearNResult {
	slot := &p.linearPlans[length]
	slot.once.Do(func() {
		slot.result = p.deriveLinearN(length)
	})
	return slot.result
}

func (p *PlayerProgram) deriveLinearN(length int) (res linearNResult) {
	analysis := newLinearNAnalysis(length)
	rt := newRuntime(p.source, p.parsed, p.templates, p.dates, p.dispatch, false, p.globalCount, analysis, nil)
	defer func() {
		if rec := recover(); rec != nil {
			switch e := rec.(type) {
			case *linearNFailure:
				msg := e.message
				if msg == "" {
					msg = "analysis failed"
				}
				res = linearNResult{reason: truncStr(msg, 160)}
			case *UnsupportedPlayerError:
				msg := e.Message
				if msg == "" {
					msg = "interpreter limit"
				}
				res = linearNResult{reason: truncStr(msg, 160)}
			case *jsThrown:
				res = linearNResult{reason: "JavaScript exception"}
			default:
				panic(rec)
			}
		}
	}()
	return analysis.finish(p.nPlan.execute(rt, nil), rt)
}

func truncStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

func (p *PlayerProgram) run(input u16str, transform func(*jsRuntime) jsValue) (out u16str, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			switch e := rec.(type) {
			case *UnsupportedPlayerError:
				out = nil
				err = e
			case *jsThrown:
				msg := "JavaScript exception"
				if s, ok := e.value.(jsString); ok {
					lim := len(s.val)
					if lim > 160 {
						lim = 160
					}
					msg = u16ToUTF8(s.val[:lim])
				}
				out = nil
				err = &UnsupportedPlayerError{Message: "Transform threw: " + msg}
			default:
				panic(rec)
			}
		}
	}()
	if len(input) > 16_384 {
		unsupported("Challenge length limit exceeded")
	}
	rt := newRuntime(p.source, p.parsed, p.templates, p.dates, p.dispatch, false, p.globalCount, nil, nil)
	rt.challenge = input
	rt.hasChallenge = true
	val := transform(rt)
	s, ok := val.(jsString)
	if !ok {
		unsupported("Transform did not return a string")
	}
	if len(s.val) > 65_536 {
		unsupported("Transform output limit exceeded")
	}
	return s.val, nil
}

func validateSignatureExpression(expr exprNode) {
	var isArg func(exprNode) bool
	isArg = func(e exprNode) bool {
		switch x := e.(type) {
		case *idExpr:
			return x.name == "INPUT"
		case *litExpr:
			_, ok := x.value.(jsNumber)
			return ok
		case *unaryExpr:
			return (x.op == "+" || x.op == "-") && isArg(x.expr)
		default:
			return false
		}
	}
	call, ok := expr.(*callExpr)
	if !ok || call.construct {
		unsupported("Signature hint must be a function call with numeric arguments and INPUT")
	}
	if _, ok := call.fn.(*idExpr); !ok {
		unsupported("Signature hint must be a function call with numeric arguments and INPUT")
	}
	inputCount := 0
	for _, a := range call.args {
		if !isArg(a) {
			unsupported("Signature hint must be a function call with numeric arguments and INPUT")
		}
		if id, ok := a.(*idExpr); ok && id.name == "INPUT" {
			inputCount++
		}
	}
	if inputCount != 1 {
		unsupported("Signature hint must be a function call with numeric arguments and INPUT")
	}
}

func templateSafe(expr exprNode) bool {
	switch e := expr.(type) {
	case *litExpr, *functionExpr:
		return true
	case *arrayExpr:
		for _, it := range e.items {
			if !templateSafe(it) {
				return false
			}
		}
		return true
	case *objectExpr:
		for _, it := range e.items {
			if !templateSafe(it.val) {
				return false
			}
		}
		return true
	case *callExpr:
		if e.construct {
			return false
		}
		mem, ok := e.fn.(*memberExpr)
		if !ok {
			return false
		}
		tl, ok := mem.target.(*litExpr)
		if !ok {
			return false
		}
		if _, isStr := tl.value.(jsString); !isStr {
			return false
		}
		kl, ok := mem.key.(*litExpr)
		if !ok {
			return false
		}
		ks, ok := kl.value.(jsString)
		if !ok || !u16EqualASCII(ks.val, "split") {
			return false
		}
		for _, a := range e.args {
			if _, ok := a.(*litExpr); !ok {
				return false
			}
		}
		return true
	default:
		return false
	}
}

var rootArgument = newID("<n-root>")

func evalNArgs(rt *jsRuntime, args []exprNode, root *jsObject) []jsValue {
	out := make([]jsValue, len(args))
	m := map[string]jsValue{rootArgument.name: root}
	for i, a := range args {
		out[i] = rt.expression(a, m)
	}
	return out
}

type nTransformPlan struct {
	function    *functionExpr
	arguments   []exprNode
	selfRoot    bool
	mapKey      string
	constructor *functionExpr
	setter      *functionExpr
}

func (p *nTransformPlan) execute(rt *jsRuntime, input u16str) jsValue {
	rt.challenge = input
	rt.hasChallenge = true
	root := makeNRoot(rt, p.constructor, p.mapKey, true, input, p.setter)
	args := make([]jsValue, len(p.arguments))
	m := map[string]jsValue{rootArgument.name: root}
	for i, a := range p.arguments {
		if lit, ok := a.(*litExpr); ok {
			rt.tick(1)
			args[i] = lit.value
		} else if a == rootArgument {
			rt.tick(1)
			args[i] = root
		} else {
			args[i] = rt.expression(a, m)
		}
	}
	var self jsValue = jsUndefined
	if p.selfRoot {
		self = root
	}
	rt.invoke(rt.makeFunction(p.function), self, args, false, nil)
	if mp, ok := root.fields[p.mapKey].(*jsObject); ok {
		if res, ok := mp.fields["n"]; ok {
			return res
		}
	}
	unsupported("n transform removed its result")
	return jsUndefined
}

func makeNRoot(rt *jsRuntime, ctor *functionExpr, mapKey string, hasMapKey bool, input u16str, setter *functionExpr) *jsObject {
	root := &jsObject{fields: make(map[string]jsValue)}
	rt.invoke(rt.makeFunction(ctor), root, []jsValue{jsString{}, jsTrue}, false, nil)
	root.fields["set"] = rt.makeFunction(setter)
	if hasMapKey {
		mp, ok := root.fields[mapKey].(*jsObject)
		if !ok {
			unsupported("Unsupported n parameter table")
		}
		mp.fields["n"] = rt.input(input)
	}
	return root
}

type nCandidate struct {
	fn       *functionExpr
	args     []exprNode
	selfRoot bool
	level    int
	label    string
}

type nCandidateKey struct {
	label    string
	args     []exprNode
	selfRoot bool
}

func nCandidateKeyEqual(a, b nCandidateKey) bool {
	if a.label != b.label || a.selfRoot != b.selfRoot || len(a.args) != len(b.args) {
		return false
	}
	for i := range a.args {
		if !exprEqual(a.args[i], b.args[i]) {
			return false
		}
	}
	return true
}

func containsNCandidateKey(list []nCandidateKey, key nCandidateKey) bool {
	for _, k := range list {
		if nCandidateKeyEqual(k, key) {
			return true
		}
	}
	return false
}

func discoverN(source *sourceIndex, name string, rt *jsRuntime) *nTransformPlan {
	budget := rt.compilationBudget
	ctor := source.classFunction(name, budget)
	getter := source.method(name, "get", rt)
	setter := source.method(name, "set", rt)
	initial := makeNRoot(rt, ctor, "", false, nil, setter)
	var tables []string
	for k, v := range initial.fields {
		if _, ok := v.(*jsObject); ok {
			tables = append(tables, k)
		}
	}
	if len(tables) != 1 {
		unsupported("Cannot identify n parameter table")
	}
	mapKey := tables[0]
	pending := []nCandidate{
		{fn: ctor, args: []exprNode{litStrASCII(""), litBool(true)}, selfRoot: true, level: 0, label: "constructor"},
		{fn: getter, args: []exprNode{litStrASCII("n")}, selfRoot: true, level: 0, label: "getter"},
	}
	var seen []nCandidateKey
	probe := u16FromASCII("KdrqFlzJXl9EcCwlmEy")
	probe2 := u16FromASCII("0123456789abcdefghijklmno")
	cursor := 0
	var selectedKey *nCandidateKey
	var selectedPlan *nTransformPlan
	lastError := "No n-table update found"

	for cursor < len(pending) {
		if len(pending) > 64 {
			unsupported("n discovery dependency limit exceeded")
		}
		cand := pending[cursor]
		cursor++
		if cand.level > 8 {
			continue
		}
		key := nCandidateKey{label: cand.label, args: cand.args, selfRoot: cand.selfRoot}
		if containsNCandidateKey(seen, key) {
			if selectedKey != nil && nCandidateKeyEqual(*selectedKey, key) {
				unsupported("Ambiguous repeated n-table updates")
			}
			continue
		}
		seen = append(seen, key)

		root := makeNRoot(rt, ctor, mapKey, true, probe, setter)
		rt.challenge = probe
		rt.hasChallenge = true
		args := evalNArgs(rt, cand.args, root)
		conflicting := false
		if cand.label != "constructor" {
			func() {
				defer func() {
					if rec := recover(); rec != nil {
						switch e := rec.(type) {
						case *UnsupportedPlayerError:
							if e.Message != "" {
								lastError = e.Message
							}
						case *jsThrown:
						default:
							panic(rec)
						}
					}
				}()
				var self jsValue = jsUndefined
				if cand.selfRoot {
					self = root
				}
				rt.invoke(rt.makeFunction(cand.fn), self, args, false, nil)
				if mp, ok := root.fields[mapKey].(*jsObject); ok {
					if res, ok := mp.fields["n"].(jsString); ok && !u16Equal(res.val, probe) {
						plan := &nTransformPlan{
							function:    cand.fn,
							arguments:   cand.args,
							selfRoot:    cand.selfRoot,
							mapKey:      mapKey,
							constructor: ctor,
							setter:      setter,
						}
						second := plan.execute(rt, probe2)
						if s2, ok := second.(jsString); ok && !u16Equal(s2.val, probe2) && len(s2.val) < 256 {
							if selectedPlan != nil {
								conflicting = true
							} else {
								kc := key
								selectedKey = &kc
								selectedPlan = plan
							}
						}
					}
				}
			}()
		}
		if conflicting {
			unsupported("Ambiguous n-table updates")
		}
		if selectedKey != nil && nCandidateKeyEqual(*selectedKey, key) {
			continue
		}

		cleanRoot := makeNRoot(rt, ctor, mapKey, true, probe, setter)
		var self jsValue = jsUndefined
		if cand.selfRoot {
			self = cleanRoot
		}
		env := rt.functionEnv(rt.makeFunction(cand.fn), self, evalNArgs(rt, cand.args, cleanRoot), nil)
		bindings := make(map[string]exprNode)
		if cand.selfRoot {
			bindings["this"] = rootArgument
		} else {
			bindings["this"] = &litExpr{value: jsUndefined}
		}
		for i, pname := range cand.fn.params {
			if i < len(cand.args) {
				bindings[pname] = cand.args[i]
			} else {
				bindings[pname] = &litExpr{value: jsUndefined}
			}
		}
		prefix := make(map[*varsStmt]struct{})
		for _, stmt := range cand.fn.body.statements {
			vs, ok := stmt.(*varsStmt)
			if !ok {
				break
			}
			allConst := true
			for _, it := range vs.items {
				if it.init != nil && !isConstExpr(it.init) {
					allConst = false
					break
				}
			}
			if !allConst {
				break
			}
			for _, it := range vs.items {
				if it.init != nil {
					bound := substituteExpr(it.init, bindings, env, budget)
					if bound == nil {
						delete(bindings, it.name)
					} else {
						validateDepth(bound, budget)
						bindings[it.name] = bound
					}
				}
			}
			rt.exec(vs, env)
			prefix[vs] = struct{}{}
		}
		rootNames := make(map[string]struct{})
		dynamic := make(map[string]struct{})
		for k, v := range bindings {
			if v == rootArgument {
				rootNames[k] = struct{}{}
			}
			if dependsOnRoot(v, budget) {
				dynamic[k] = struct{}{}
			}
		}
		var rootArgumentExpr func(exprNode) bool
		rootArgumentExpr = func(e exprNode) bool {
			switch x := e.(type) {
			case *idExpr:
				_, ok := rootNames[x.name]
				return ok
			case *conditionalExpr:
				return rootArgumentExpr(x.yes) || rootArgumentExpr(x.no)
			case *binaryExpr:
				if x.op == "&&" || x.op == "||" || x.op == "??" {
					return rootArgumentExpr(x.left) || rootArgumentExpr(x.right)
				}
				return (x.op == "," || x.op == "=") && rootArgumentExpr(x.right)
			case *arrayExpr:
				for _, it := range x.items {
					if rootArgumentExpr(it) {
						return true
					}
				}
			case *objectExpr:
				for _, it := range x.items {
					if rootArgumentExpr(it.val) {
						return true
					}
				}
			case *callExpr:
				for _, it := range x.args {
					if rootArgumentExpr(it) {
						return true
					}
				}
			}
			return false
		}

		rootWrite := false
		discardedWrite := false
		unresolvedRootCalls := 0
		var discovered []nCandidate
		rootMapNode := &memberExpr{target: rootArgument, key: litStrASCII(mapKey)}
		rootNNode := &memberExpr{target: rootMapNode, key: litStrASCII("n")}

		walkStmt(cand.fn.body, rt, env, dynamic, nil, func(target exprNode) {
			if id, ok := target.(*idExpr); ok {
				o := env.owner(id.name)
				if o == nil || o.frame == nil {
					discardedWrite = true
				}
				delete(bindings, id.name)
				dynamic[id.name] = struct{}{}
			} else if mem, ok := target.(*memberExpr); ok {
				var base exprNode = mem
				for {
					m, isM := base.(*memberExpr)
					if !isM {
						break
					}
					base = m.target
				}
				bound := substituteExpr(base, bindings, env, budget)
				if bound != rootArgument {
					bid, ok := bound.(*idExpr)
					o := (*jsEnv)(nil)
					if ok {
						o = env.owner(bid.name)
					}
					if !ok || o == nil || o.frame == nil {
						discardedWrite = true
					}
				}
				if exprEqual(substituteExpr(mem.target, bindings, env, budget), rootMapNode) {
					discardedWrite = true
				}
				if exprEqual(substituteExpr(mem, bindings, env, budget), rootNNode) {
					rootWrite = true
				}
			}
		}, prefix, func(call *callExpr, guards []exprNode) {
			target := call.fn
			selfRoot := false
			argExprs := call.args
			if len(discovered) > 0 {
				if mem, ok := target.(*memberExpr); ok && rootArgumentExpr(mem.target) {
					unresolvedRootCalls++
					return
				}
			}
			isDirectID := false
			if _, ok := target.(*idExpr); ok {
				isDirectID = true
			}
			isCallApply := false
			if mem, ok := target.(*memberExpr); ok {
				if _, ok := mem.target.(*idExpr); ok {
					if kl, ok := mem.key.(*litExpr); ok {
						if ks, ok := kl.value.(jsString); ok && (u16EqualASCII(ks.val, "call") || u16EqualASCII(ks.val, "apply")) {
							isCallApply = true
						}
					}
				}
			}
			if !isDirectID && !isCallApply {
				return
			}
			hasRootTail := false
			if len(discovered) > 0 {
				for _, a := range argExprs {
					if rootArgumentExpr(a) {
						hasRootTail = true
						break
					}
				}
			}
			if hasRootTail {
				unresolvedRootCalls++
			}
			if mem, ok := target.(*memberExpr); ok && len(argExprs) > 0 {
				if tid, ok := mem.target.(*idExpr); ok {
					if kl, ok := mem.key.(*litExpr); ok {
						if ks, ok := kl.value.(jsString); ok && u16EqualASCII(ks.val, "call") {
							if !isConstExpr(argExprs[0]) {
								return
							}
							sv := substituteExpr(argExprs[0], bindings, env, budget)
							if sv == nil {
								return
							}
							isR := sv == rootArgument
							isU := exprEqual(sv, &litExpr{value: jsUndefined})
							if !isR && !isU {
								return
							}
							selfRoot = isR
							argExprs = argExprs[1:]
							target = tid
						}
					}
				}
			}
			tid, ok := target.(*idExpr)
			if !ok || call.construct {
				return
			}
			if o := env.owner(tid.name); o != nil && o.frame != nil {
				return
			}
			if _, dyn := dynamic[tid.name]; dyn {
				return
			}
			for _, a := range argExprs {
				if !isConstExpr(a) {
					return
				}
			}
			boundArgs := make([]exprNode, len(argExprs))
			for i, a := range argExprs {
				ba := substituteExpr(a, bindings, env, budget)
				if ba == nil {
					return
				}
				validateDepth(ba, budget)
				boundArgs[i] = ba
			}
			var values []jsValue
			evalOK := func() (ok bool) {
				defer func() {
					if rec := recover(); rec != nil {
						switch rec.(type) {
						case *jsThrown, *UnsupportedPlayerError:
							ok = false
						default:
							panic(rec)
						}
					}
				}()
				values = evalNArgs(rt, boundArgs, cleanRoot)
				return true
			}()
			if !evalOK {
				return
			}
			hasCleanRoot := false
			for _, v := range values {
				if v == cleanRoot {
					hasCleanRoot = true
					break
				}
			}
			if !selfRoot && !hasCleanRoot {
				if hasRootTail && allSimpleNValues(values) {
					unresolvedRootCalls--
				}
				return
			}
			for _, v := range values {
				if v != cleanRoot && !isSimpleNValue(v) {
					return
				}
			}
			var resolvedFn jsValue
			resOK := func() (ok bool) {
				defer func() {
					if rec := recover(); rec != nil {
						if _, isU := rec.(*UnsupportedPlayerError); isU {
							ok = false
						} else {
							panic(rec)
						}
					}
				}()
				resolvedFn = rt.resolve(tid.name)
				return true
			}()
			if !resOK {
				return
			}
			jsf, ok := resolvedFn.(*jsFunction)
			if !ok {
				return
			}
			for _, g := range guards {
				bound := substituteExpr(g, bindings, env, budget)
				if bound != nil {
					validateDepth(bound, budget)
				}
				if bound == nil || inputDependentGuard(bound, rt, mapKey) {
					lastError = "Cannot discard input-dependent n control flow"
					return
				}
			}
			if len(pending)+len(discovered) >= 64 {
				unsupported("n discovery dependency limit exceeded")
			}
			discovered = append(discovered, nCandidate{fn: jsf.code, args: boundArgs, selfRoot: selfRoot, level: cand.level + 1, label: tid.name})
			if hasRootTail {
				unresolvedRootCalls--
			}
		})
		if !rootWrite && !discardedWrite && unresolvedRootCalls == 0 {
			pending = append(pending, discovered...)
		}
	}
	if selectedPlan != nil {
		return selectedPlan
	}
	unsupported("Cannot isolate n transform: " + lastError)
	return nil
}

func isSimpleNValue(v jsValue) bool {
	switch v.(type) {
	case jsNumber, jsString, jsBoolean, jsUndefinedType, jsNullType:
		return true
	default:
		return false
	}
}

func allSimpleNValues(vals []jsValue) bool {
	for _, v := range vals {
		if !isSimpleNValue(v) {
			return false
		}
	}
	return true
}

func isConstExpr(expr exprNode) bool {
	switch e := expr.(type) {
	case *litExpr, *idExpr:
		return true
	case *unaryExpr:
		switch e.op {
		case "!", "~", "+", "-", "typeof", "void":
			return isConstExpr(e.expr)
		default:
			return false
		}
	case *binaryExpr:
		_, isAssign := assignmentOperators[e.op]
		return !isAssign && isConstExpr(e.left) && isConstExpr(e.right)
	case *memberExpr:
		return isConstExpr(e.target) && isConstExpr(e.key)
	case *conditionalExpr:
		return isConstExpr(e.test) && isConstExpr(e.yes) && isConstExpr(e.no)
	default:
		return false
	}
}

func substituteExpr(expr exprNode, bindings map[string]exprNode, env *jsEnv, budget *compilationBudget) exprNode {
	budget.step()
	_, isLit := expr.(*litExpr)
	_, isID := expr.(*idExpr)
	if !isLit && !isID {
		budget.reserveSyntax(1)
	}
	switch e := expr.(type) {
	case *litExpr:
		return e
	case *idExpr:
		if b, ok := bindings[e.name]; ok {
			return b
		}
		o := env.owner(e.name)
		if o == nil || o.frame == nil {
			return e
		}
		return nil
	case *unaryExpr:
		c := substituteExpr(e.expr, bindings, env, budget)
		if c == nil {
			return nil
		}
		return &unaryExpr{op: e.op, expr: c}
	case *binaryExpr:
		l := substituteExpr(e.left, bindings, env, budget)
		if l == nil {
			return nil
		}
		r := substituteExpr(e.right, bindings, env, budget)
		if r == nil {
			return nil
		}
		return &binaryExpr{op: e.op, left: l, right: r}
	case *memberExpr:
		t := substituteExpr(e.target, bindings, env, budget)
		if t == nil {
			return nil
		}
		k := substituteExpr(e.key, bindings, env, budget)
		if k == nil {
			return nil
		}
		return &memberExpr{target: t, key: k}
	case *conditionalExpr:
		t := substituteExpr(e.test, bindings, env, budget)
		if t == nil {
			return nil
		}
		y := substituteExpr(e.yes, bindings, env, budget)
		if y == nil {
			return nil
		}
		n := substituteExpr(e.no, bindings, env, budget)
		if n == nil {
			return nil
		}
		return &conditionalExpr{test: t, yes: y, no: n}
	case *callExpr:
		fn := substituteExpr(e.fn, bindings, env, budget)
		if fn == nil {
			return nil
		}
		args := make([]exprNode, len(e.args))
		for i, a := range e.args {
			sa := substituteExpr(a, bindings, env, budget)
			if sa == nil {
				return nil
			}
			args[i] = sa
		}
		return &callExpr{fn: fn, args: args, construct: e.construct}
	default:
		return nil
	}
}

func dependsOnRoot(expr exprNode, budget *compilationBudget) bool {
	budget.step()
	switch e := expr.(type) {
	case *idExpr:
		return e == rootArgument
	case *unaryExpr:
		return dependsOnRoot(e.expr, budget)
	case *binaryExpr:
		return dependsOnRoot(e.left, budget) || dependsOnRoot(e.right, budget)
	case *memberExpr:
		return dependsOnRoot(e.target, budget) || dependsOnRoot(e.key, budget)
	case *conditionalExpr:
		return dependsOnRoot(e.test, budget) || dependsOnRoot(e.yes, budget) || dependsOnRoot(e.no, budget)
	default:
		return false
	}
}

func inputDependentGuard(expr exprNode, rt *jsRuntime, mapKey string) bool {
	var rootPath func(exprNode) ([]string, bool)
	rootPath = func(e exprNode) ([]string, bool) {
		if e == rootArgument {
			return nil, true
		}
		mem, ok := e.(*memberExpr)
		if !ok {
			return nil, false
		}
		parent, ok := rootPath(mem.target)
		if !ok {
			return nil, false
		}
		if !isConstExpr(mem.key) || dependsOnRoot(mem.key, rt.compilationBudget) {
			return nil, false
		}
		var key string
		evalOK := func() (ok bool) {
			defer func() {
				if rec := recover(); rec != nil {
					switch rec.(type) {
					case *UnsupportedPlayerError, *jsThrown:
						ok = false
					default:
						panic(rec)
					}
				}
			}()
			key = u16ToKey(jsValueText(rt.expression(mem.key, nil)))
			return true
		}()
		if !evalOK {
			return nil, false
		}
		return append(parent, key), true
	}

	var sensitive func(exprNode) bool
	sensitive = func(e exprNode) bool {
		if path, ok := rootPath(e); ok {
			return len(path) == 0 || (path[0] == mapKey && (len(path) == 1 || path[1] == "n"))
		}
		switch x := e.(type) {
		case *litExpr, *idExpr:
			return false
		case *unaryExpr:
			return sensitive(x.expr)
		case *binaryExpr:
			return sensitive(x.left) || sensitive(x.right)
		case *memberExpr:
			return sensitive(x.target) || sensitive(x.key)
		case *conditionalExpr:
			return sensitive(x.test) || sensitive(x.yes) || sensitive(x.no)
		case *callExpr:
			if mem, ok := x.fn.(*memberExpr); ok {
				if path, ok := rootPath(mem.target); ok && len(path) == 0 {
					return true
				}
			}
			if sensitive(x.fn) {
				return true
			}
			for _, a := range x.args {
				if sensitive(a) {
					return true
				}
			}
			return false
		default:
			return true
		}
	}
	return sensitive(expr)
}

func knownTruth(expr exprNode, rt *jsRuntime, env *jsEnv, dynamic map[string]struct{}) (val bool, ok bool) {
	if b, isB := expr.(*binaryExpr); isB {
		if b.op == "&&" {
			lv, lok := knownTruth(b.left, rt, env, dynamic)
			if lok && !lv {
				return false, true
			}
			if lok && lv {
				return knownTruth(b.right, rt, env, dynamic)
			}
			return false, false
		}
		if b.op == "||" {
			lv, lok := knownTruth(b.left, rt, env, dynamic)
			if lok && lv {
				return true, true
			}
			if lok && !lv {
				return knownTruth(b.right, rt, env, dynamic)
			}
			return false, false
		}
	}
	var independent func(exprNode) bool
	independent = func(e exprNode) bool {
		switch x := e.(type) {
		case *litExpr:
			return true
		case *idExpr:
			o := env.owner(x.name)
			if o != nil && o.frame != nil {
				v, _ := o.get(x.name)
				_, dyn := dynamic[x.name]
				_, isObj := v.(*jsObject)
				_, isArr := v.(*jsArray)
				return !dyn && v != jsUndefined && !isObj && !isArr
			}
			return rt.source.hasDefinition(x.name)
		case *memberExpr:
			return independent(x.target) && independent(x.key)
		case *unaryExpr:
			return isConstExpr(x) && independent(x.expr)
		case *binaryExpr:
			return isConstExpr(x) && independent(x.left) && independent(x.right)
		default:
			return false
		}
	}
	if !independent(expr) {
		return false, false
	}
	defer func() {
		if rec := recover(); rec != nil {
			switch rec.(type) {
			case *UnsupportedPlayerError, *jsThrown:
				val = false
				ok = false
			default:
				panic(rec)
			}
		}
	}()
	return jsTruth(rt.eval(expr, env)), true
}

type discoveryFlow struct {
	guards []exprNode
	exits  bool
}

func appendGuards(a []exprNode, b ...exprNode) []exprNode {
	if len(a)+len(b) > 128 {
		unsupported("n control-flow limit exceeded")
	}
	out := make([]exprNode, len(a)+len(b))
	copy(out, a)
	copy(out[len(a):], b)
	return out
}

func walkStmt(
	stmt stmtNode,
	rt *jsRuntime,
	env *jsEnv,
	dynamic map[string]struct{},
	guards []exprNode,
	write func(exprNode),
	prefix map[*varsStmt]struct{},
	visit func(*callExpr, []exprNode),
) discoveryFlow {
	if len(guards) > 128 {
		unsupported("n control-flow limit exceeded")
	}
	expr := func(e exprNode, path []exprNode) {
		walkExpr(e, rt, env, dynamic, path, write, visit)
	}
	child := func(s stmtNode, path []exprNode) discoveryFlow {
		return walkStmt(s, rt, env, dynamic, path, write, prefix, visit)
	}
	switch s := stmt.(type) {
	case *blockStmt:
		var tail []exprNode
		for _, sub := range s.statements {
			flow := child(sub, appendGuards(guards, tail...))
			tail = appendGuards(tail, flow.guards...)
			if flow.exits {
				return discoveryFlow{guards: tail, exits: true}
			}
		}
		return discoveryFlow{guards: tail}
	case *expressionStmt:
		expr(s.expr, guards)
	case *varsStmt:
		_, inPref := prefix[s]
		for _, it := range s.items {
			if it.init != nil {
				expr(it.init, guards)
				if !inPref {
					write(newID(it.name))
				}
			}
		}
	case *ifStmt:
		expr(s.test, guards)
		if known, ok := knownTruth(s.test, rt, env, dynamic); ok {
			if known {
				return child(s.yes, guards)
			}
			if s.no != nil {
				return child(s.no, guards)
			}
			return discoveryFlow{}
		}
		path := appendGuards(guards, s.test)
		yes := child(s.yes, path)
		no := discoveryFlow{}
		if s.no != nil {
			no = child(s.no, path)
		}
		var tail []exprNode
		if yes.exits || no.exits || len(yes.guards) > 0 || len(no.guards) > 0 {
			tail = appendGuards(tail, s.test)
			tail = appendGuards(tail, yes.guards...)
			tail = appendGuards(tail, no.guards...)
		}
		return discoveryFlow{guards: tail, exits: yes.exits && no.exits}
	case *returnStmt:
		if s.expr != nil {
			expr(s.expr, guards)
		}
		return discoveryFlow{exits: true}
	case *throwStmt:
		expr(s.expr, guards)
		return discoveryFlow{exits: true}
	case *jumpStmt:
		return discoveryFlow{exits: true}
	case *loopStmt:
		if s.init != nil {
			child(s.init, guards)
		}
		known := false
		hasKnown := false
		if s.test != nil {
			expr(s.test, guards)
			known, hasKnown = knownTruth(s.test, rt, env, dynamic)
		}
		g := exprNode(rootArgument)
		if s.test != nil && !hasKnown {
			g = s.test
		}
		path := appendGuards(guards, g)
		if s.update != nil {
			expr(s.update, path)
		}
		if s.test == nil || !(hasKnown && !known) {
			body := child(s.body, path)
			if body.exits || len(body.guards) > 0 {
				var tail []exprNode
				if s.test != nil {
					tail = appendGuards(tail, s.test)
				}
				tail = appendGuards(tail, body.guards...)
				return discoveryFlow{guards: tail}
			}
		}
	case *labelStmt:
		return child(s.body, guards)
	case *tryStmt:
		body := child(s.body, guards)
		var handler, finalizer discoveryFlow
		if s.handler != nil {
			handler = child(s.handler, appendGuards(guards, rootArgument))
		}
		if s.finalizer != nil {
			finalizer = child(s.finalizer, guards)
		}
		tail := appendGuards(body.guards, handler.guards...)
		tail = appendGuards(tail, finalizer.guards...)
		return discoveryFlow{
			guards: tail,
			exits:  finalizer.exits || (body.exits && (s.handler == nil || handler.exits)),
		}
	case *switchStmt:
		expr(s.expr, guards)
		casePath := appendGuards(guards, s.expr)
		anyGuardOrExit := false
		hasDefault := false
		allExit := true
		var collected []exprNode
		for _, c := range s.cases {
			if c.key != nil {
				expr(c.key, guards)
			} else {
				hasDefault = true
			}
			f := child(&blockStmt{statements: c.statements}, casePath)
			if f.exits || len(f.guards) > 0 {
				anyGuardOrExit = true
			}
			if !f.exits {
				allExit = false
			}
			collected = appendGuards(collected, f.guards...)
		}
		var tail []exprNode
		if anyGuardOrExit {
			tail = appendGuards([]exprNode{s.expr}, collected...)
		}
		return discoveryFlow{guards: tail, exits: hasDefault && allExit}
	}
	return discoveryFlow{}
}

func walkExpr(
	e exprNode,
	rt *jsRuntime,
	env *jsEnv,
	dynamic map[string]struct{},
	guards []exprNode,
	write func(exprNode),
	visit func(*callExpr, []exprNode),
) {
	if len(guards) > 128 {
		unsupported("n control-flow limit exceeded")
	}
	switch x := e.(type) {
	case *callExpr:
		visit(x, guards)
		walkExpr(x.fn, rt, env, dynamic, guards, write, visit)
		for _, a := range x.args {
			walkExpr(a, rt, env, dynamic, guards, write, visit)
		}
	case *unaryExpr:
		walkExpr(x.expr, rt, env, dynamic, guards, write, visit)
		if x.op == "delete" {
			write(x.expr)
		}
	case *binaryExpr:
		walkExpr(x.left, rt, env, dynamic, guards, write, visit)
		logical := x.op == "&&" || x.op == "||"
		known, hasKnown := false, false
		if logical {
			known, hasKnown = knownTruth(x.left, rt, env, dynamic)
		}
		if !(x.op == "&&" && hasKnown && !known) && !(x.op == "||" && hasKnown && known) {
			rPath := guards
			if logical && !hasKnown {
				rPath = appendGuards(guards, x.left)
			}
			walkExpr(x.right, rt, env, dynamic, rPath, write, visit)
		}
		if _, isAssign := assignmentOperators[x.op]; isAssign {
			write(x.left)
		}
	case *conditionalExpr:
		walkExpr(x.test, rt, env, dynamic, guards, write, visit)
		known, hasKnown := knownTruth(x.test, rt, env, dynamic)
		path := guards
		if !hasKnown {
			path = appendGuards(guards, x.test)
		}
		if !(hasKnown && !known) {
			walkExpr(x.yes, rt, env, dynamic, path, write, visit)
		}
		if !(hasKnown && known) {
			walkExpr(x.no, rt, env, dynamic, path, write, visit)
		}
	case *memberExpr:
		walkExpr(x.target, rt, env, dynamic, guards, write, visit)
		walkExpr(x.key, rt, env, dynamic, guards, write, visit)
	case *updateExpr:
		walkExpr(x.target, rt, env, dynamic, guards, write, visit)
		write(x.target)
	case *arrayExpr:
		for _, it := range x.items {
			walkExpr(it, rt, env, dynamic, guards, write, visit)
		}
	case *objectExpr:
		for _, it := range x.items {
			walkExpr(it.val, rt, env, dynamic, guards, write, visit)
		}
	case *functionExpr:
		pending := []syntaxNode{x.body}
		for len(pending) > 0 {
			node := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			var target exprNode
			switch n := node.(type) {
			case *binaryExpr:
				if _, isA := assignmentOperators[n.op]; isA {
					target = n.left
				}
			case *updateExpr:
				target = n.target
			case *unaryExpr:
				if n.op == "delete" {
					target = n.expr
				}
			}
			if target != nil {
				base := target
				for {
					m, ok := base.(*memberExpr)
					if !ok {
						break
					}
					base = m.target
				}
				if id, ok := base.(*idExpr); ok && id.slot < 0 {
					write(target)
				}
			}
			syntaxChildren(node, func(ch syntaxNode) {
				pending = append(pending, ch)
			})
		}
	}
}
