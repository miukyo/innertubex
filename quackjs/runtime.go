package quackjs

import (
	"math"
	"math/bits"
	"strconv"
)

type jsEnv struct {
	parent   *jsEnv
	names    map[string]int
	entries  map[string]jsValue
	revision int
	slots    []jsValue
	frame    *jsEnv
}

func newEnv(parent *jsEnv, names map[string]int) *jsEnv {
	var slots []jsValue
	if len(names) > 0 {
		slots = make([]jsValue, len(names))
		for i := range slots {
			slots[i] = jsUndefined
		}
	}
	env := &jsEnv{parent: parent, names: names, slots: slots}
	if names != nil {
		env.frame = env
	} else if parent != nil {
		env.frame = parent.frame
	}
	return env
}

func (e *jsEnv) ensureEntries() map[string]jsValue {
	if e.entries == nil {
		e.entries = make(map[string]jsValue)
	}
	return e.entries
}

func (e *jsEnv) owner(name string) *jsEnv {
	for cur := e; cur != nil; cur = cur.parent {
		if cur.names != nil {
			if _, ok := cur.names[name]; ok {
				return cur
			}
		}
		if cur.entries != nil {
			if _, ok := cur.entries[name]; ok {
				return cur
			}
		}
	}
	return nil
}

func (e *jsEnv) get(name string) (jsValue, bool) {
	if e.names != nil {
		if slot, ok := e.names[name]; ok {
			return e.slots[slot], true
		}
	}
	if e.entries != nil {
		v, ok := e.entries[name]
		return v, ok
	}
	return nil, false
}

func (e *jsEnv) set(name string, val jsValue) {
	if e.names != nil {
		if slot, ok := e.names[name]; ok {
			e.slots[slot] = val
			return
		}
	}
	e.ensureEntries()[name] = val
	e.revision++
}

type primitiveHint uint8

const (
	hintDefault primitiveHint = iota
	hintNumber
	hintString
)

type jsRuntime struct {
	source            *sourceIndex
	parsed            map[string]exprNode
	templates         map[string]jsValue
	dates             map[string]float64
	dispatch          map[dispatchKey]*blockStmt
	definitions       map[string]exprNode
	constantDates     map[string]float64
	specializedBodies map[dispatchKey]*blockStmt
	global            *jsEnv
	globalSlots       []jsValue
	globalRevision    int
	resolving         map[string]struct{}
	steps             int
	allocated         int
	calls             int
	challenge         u16str
	hasChallenge      bool
	handlers          int
	expressionDepth   int
	conversionDepth   int
	joiningArrays     map[*jsArray]struct{}
	analysis          *linearNAnalysis
	compilationBudget *compilationBudget
}

func newRuntime(
	source *sourceIndex,
	parsed map[string]exprNode,
	templates map[string]jsValue,
	dates map[string]float64,
	dispatch map[dispatchKey]*blockStmt,
	recordDispatch bool,
	globalCount int,
	analysis *linearNAnalysis,
	budget *compilationBudget,
) *jsRuntime {
	if budget == nil {
		budget = &compilationBudget{}
	}
	var spec map[dispatchKey]*blockStmt
	if recordDispatch {
		spec = make(map[dispatchKey]*blockStmt)
	}
	var gSlots []jsValue
	if globalCount > 0 {
		gSlots = make([]jsValue, globalCount)
	}
	return &jsRuntime{
		source:            source,
		parsed:            parsed,
		templates:         templates,
		dates:             dates,
		dispatch:          dispatch,
		definitions:       make(map[string]exprNode),
		constantDates:     make(map[string]float64),
		specializedBodies: spec,
		global:            newEnv(nil, nil),
		globalSlots:       gSlots,
		resolving:         make(map[string]struct{}),
		joiningArrays:     make(map[*jsArray]struct{}),
		analysis:          analysis,
		compilationBudget: budget,
	}
}

func (r *jsRuntime) chargedSteps() int       { return r.steps }
func (r *jsRuntime) chargedAllocation() int  { return r.allocated }
func (r *jsRuntime) handlingException() bool { return r.handlers > 0 }

func (r *jsRuntime) input(val u16str) jsValue {
	if r.analysis != nil {
		return r.analysis.input()
	}
	return jsString{val: val}
}

func (r *jsRuntime) plainArrayNumberContext() bool {
	return r.conversionDepth == 0 && r.calls <= 61
}

func (r *jsRuntime) symbolicContext() {
	if r.conversionDepth != 0 {
		linearReject("symbolic coercion context")
	}
}

func (r *jsRuntime) tick(cost int) {
	if cost < 0 || cost > 2_000_000-r.steps {
		unsupported("Execution step limit exceeded")
	}
	r.steps += cost
}

func (r *jsRuntime) allocate(size int) {
	if size < 0 || size > 65_536 {
		unsupported("Value size limit exceeded")
	}
	r.allocated += size + 1
	if r.allocated > 2_000_000 {
		unsupported("Allocation limit exceeded")
	}
}

func (r *jsRuntime) makeArray(items []jsValue) *jsArray {
	r.allocate(len(items))
	cp := make([]jsValue, len(items))
	copy(cp, items)
	return &jsArray{values: cp}
}

func (r *jsRuntime) arrayRange(items []jsValue, start, count int) *jsArray {
	r.allocate(count)
	out := make([]jsValue, count)
	for i := 0; i < count; i++ {
		if start+i < len(items) {
			out[i] = items[start+i]
		} else {
			out[i] = jsHole
		}
	}
	return &jsArray{values: out}
}

func (r *jsRuntime) makeString(val u16str) jsString {
	r.allocate(len(val))
	return jsString{val: val}
}

func (r *jsRuntime) number(val jsValue) float64 {
	if n, ok := val.(jsNumber); ok && r.conversionDepth < 64 {
		return n.val
	}
	if arr, ok := val.(*jsArray); ok {
		if r.arrayAlwaysCoercesToNaN(arr) {
			return math.NaN()
		}
		if r.analysis != nil && r.analysis.primitiveArrayNaN(r, arr) {
			return math.NaN()
		}
	}
	inp := r.primitive(val, hintNumber)
	if s, ok := inp.(jsString); ok {
		r.tick(len(s.val))
	}
	return jsNumberValue(inp)
}

func (r *jsRuntime) int32(val jsValue) int32     { return toInt32Float(r.number(val)) }
func (r *jsRuntime) uint32(val jsValue) uint32   { return toUint32Float(r.number(val)) }
func (r *jsRuntime) integer(val jsValue) int     { return toIntegerFloat(r.number(val)) }
func (r *jsRuntime) relative(val jsValue, l int) int { return relativeIndex(r.number(val), l) }

func (r *jsRuntime) primitive(val jsValue, hint primitiveHint) jsValue {
	r.conversionDepth++
	if r.conversionDepth > 64 {
		r.conversionDepth--
		unsupported("Primitive conversion depth limit exceeded")
	}
	defer func() { r.conversionDepth-- }()
	switch v := val.(type) {
	case *jsArray, *jsObject:
		return r.ordinaryPrimitive(val, hint)
	case *jsDate:
		if hint == hintNumber {
			return jsNumber{val: v.time}
		}
		unsupported("Default date coercion is unsupported")
	case *jsFunction, *jsNative:
		txt := jsValueText(val)
		r.tick(len(txt))
		r.allocate(len(txt))
		return jsString{val: txt}
	case *jsRegexValue:
		return jsString{val: newBoundedRegex(r, v.source).literalText()}
	}
	return val
}

func (r *jsRuntime) ordinaryPrimitive(val jsValue, hint primitiveHint) jsValue {
	names := [2]string{"valueOf", "toString"}
	if hint == hintString {
		names = [2]string{"toString", "valueOf"}
	}
	for _, name := range names {
		method := r.get(val, name)
		if !isCallable(method) {
			continue
		}
		res := r.invoke(method, val, nil, false, nil)
		if !isRuntimeObject(res) {
			return res
		}
	}
	panic(newJsThrownName("TypeError"))
}

func (r *jsRuntime) stringValue(val jsValue) u16str {
	return jsValueText(r.primitive(val, hintString))
}

func (r *jsRuntime) arrayAlwaysCoercesToNaN(root *jsArray) bool {
	pending := []*jsArray{root}
	seen := make(map[*jsArray]struct{})
	hasCallable := false
	for len(pending) > 0 {
		arr := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		r.tick(1)
		if _, dup := seen[arr]; dup {
			continue
		}
		seen[arr] = struct{}{}
		r.allocate(1)
		if _, ok := arr.fields["toString"]; ok {
			return false
		}
		if _, ok := arr.fields["valueOf"]; ok {
			return false
		}
		if _, ok := arr.fields["join"]; ok {
			return false
		}
		r.tick(len(arr.values))
		for _, item := range arr.values {
			switch x := item.(type) {
			case *jsFunction, *jsNative, *jsRegexValue:
				hasCallable = true
			case *jsArray:
				r.allocate(1)
				pending = append(pending, x)
			case *jsObject:
				if _, ok := x.fields["toString"]; ok {
					return false
				}
				if _, ok := x.fields["valueOf"]; ok {
					return false
				}
			case *jsDate, linearNumber:
				return false
			case jsNumber:
				if !math.IsNaN(x.val) && !math.IsInf(x.val, 0) && (x.val != math.Floor(x.val) || math.Abs(x.val) > 9007199254740991.0) {
					return false
				}
			}
		}
	}
	return hasCallable
}

func (r *jsRuntime) joinArray(arr *jsArray, sepVal jsValue) jsValue {
	if r.analysis != nil {
		if res, ok := r.analysis.join(r, arr, sepVal); ok {
			return res
		}
	}
	length := len(arr.values)
	sep := u16FromASCII(",")
	if sepVal != jsUndefined {
		sep = r.stringValue(sepVal)
	}
	if _, active := r.joiningArrays[arr]; active {
		return jsString{}
	}
	r.joiningArrays[arr] = struct{}{}
	defer delete(r.joiningArrays, arr)

	r.tick(length)
	var out u16str
	for i := 0; i < length; i++ {
		item := arr.values[i]
		var part u16str
		if item != jsNull && item != jsUndefined && item != jsHole {
			part = r.stringValue(item)
		}
		addSep := 0
		if i > 0 {
			addSep = len(sep)
		}
		if int64(len(out))+int64(len(part))+int64(addSep) > 65_536 {
			unsupported("String size limit exceeded")
		}
		if i > 0 {
			out = append(out, sep...)
		}
		out = append(out, part...)
	}
	return r.makeString(out)
}

func isCallable(v jsValue) bool {
	if _, ok := v.(*jsFunction); ok {
		return true
	}
	n, ok := v.(*jsNative)
	return ok && n.callable
}

func isRuntimeObject(v jsValue) bool {
	switch v.(type) {
	case *jsArray, *jsObject, *jsFunction, *jsNative, *jsDate, *jsRegexValue:
		return true
	default:
		return false
	}
}

func (r *jsRuntime) find(value, search u16str, from int, backwards bool) int {
	r.tick(1)
	if len(search) == 0 {
		return from
	}
	if len(search) == 1 {
		var result int
		if backwards {
			result = u16LastIndexUnit(value, search[0], from)
			start := from
			if len(value)-1 < start {
				start = len(value) - 1
			}
			cost := start - result + 1
			if result < 0 {
				cost = start + 1
			}
			r.tick(cost)
		} else {
			result = u16IndexUnit(value, search[0], from)
			cost := result - from + 1
			if result < 0 {
				cost = len(value) - from
			}
			r.tick(cost)
		}
		return result
	}
	last := len(value) - len(search)
	if backwards {
		start := from
		if last < start {
			start = last
		}
		for idx := start; idx >= 0; idx-- {
			matched := 0
			for matched < len(search) {
				r.tick(1)
				if value[idx+matched] != search[matched] {
					break
				}
				matched++
			}
			if matched == len(search) {
				return idx
			}
		}
		return -1
	}
	for idx := from; idx <= last; idx++ {
		matched := 0
		for matched < len(search) {
			r.tick(1)
			if value[idx+matched] != search[matched] {
				break
			}
			matched++
		}
		if matched == len(search) {
			return idx
		}
	}
	return -1
}

func (r *jsRuntime) equal(a, b jsValue, strict bool) bool {
	if r.analysis != nil {
		_, la := a.(linearValue)
		_, lb := b.(linearValue)
		if la || lb {
			linearReject("input-dependent comparison")
		}
	}
	if !strict {
		if isRuntimeObject(a) && !isRuntimeObject(b) && b != jsNull && b != jsUndefined {
			return r.equal(r.primitive(a, hintDefault), b, false)
		}
		if isRuntimeObject(b) && !isRuntimeObject(a) && a != jsNull && a != jsUndefined {
			return r.equal(a, r.primitive(b, hintDefault), false)
		}
	}
	sa, isSA := a.(jsString)
	sb, isSB := b.(jsString)
	if isSA && isSB {
		if len(sa.val) == len(sb.val) {
			r.tick(len(sa.val))
		}
	} else if !strict {
		if isSA {
			r.tick(len(sa.val))
		}
		if isSB {
			r.tick(len(sb.val))
		}
	}
	return jsEqual(a, b, strict)
}

func (r *jsRuntime) resolve(name string) jsValue {
	if v, ok := r.global.get(name); ok {
		return v
	}
	_, inParsed := r.parsed[name]
	_, inDefs := r.definitions[name]
	if !inParsed && !inDefs && !r.source.hasDefinition(name) {
		if b := r.builtin(name); b != nil {
			if n, ok := b.(*jsNative); ok {
				b = n.named(name)
			}
			r.global.set(name, b)
			return b
		}
	}
	if _, dup := r.resolving[name]; dup {
		unsupported("Circular initializer '" + name + "'")
	}
	r.resolving[name] = struct{}{}
	defer delete(r.resolving, name)
	if len(r.resolving) > 64 || len(r.parsed)+len(r.definitions) > 512 {
		unsupported("Dependency limit exceeded")
	}
	expr, ok := r.parsed[name]
	if !ok {
		if d, ok := r.definitions[name]; ok {
			expr = d
		} else {
			expr = r.source.definition(name, r.compilationBudget)
			r.definitions[name] = expr
		}
	}
	var val jsValue
	if tmpl, ok := r.templates[name]; ok {
		val = r.copyTemplate(tmpl)
	} else {
		val = r.eval(expr, r.global)
	}
	r.global.set(name, val)
	return val
}

func (r *jsRuntime) eval(expr exprNode, env *jsEnv) jsValue {
	r.tick(1)
	if lit, ok := expr.(*litExpr); ok {
		if rv, isRx := lit.value.(*jsRegexValue); isRx {
			r.allocate(1)
			return &jsRegexValue{source: rv.source}
		}
		return lit.value
	}
	if id, ok := expr.(*idExpr); ok {
		if id.slot >= 0 {
			return env.frame.slots[id.slot]
		}
		if id.free && env.frame != nil && env.frame.parent == r.global {
			return r.globalValue(id)
		}
		if owner := env.owner(id.name); owner != nil {
			v, _ := owner.get(id.name)
			return v
		}
		return r.resolve(id.name)
	}
	return r.evalComplex(expr, env)
}

func (r *jsRuntime) globalValue(id *idExpr) jsValue {
	if id.globalSlot < 0 {
		return r.resolve(id.name)
	}
	if r.globalRevision != r.global.revision {
		clear(r.globalSlots)
		r.globalRevision = r.global.revision
	}
	if v := r.globalSlots[id.globalSlot]; v != nil {
		return v
	}
	v := r.resolve(id.name)
	r.globalSlots[id.globalSlot] = v
	return v
}

func (r *jsRuntime) evalComplex(expr exprNode, env *jsEnv) jsValue {
	r.expressionDepth++
	if r.expressionDepth > 256 {
		r.expressionDepth--
		unsupported("Expression execution depth limit exceeded")
	}
	defer func() { r.expressionDepth-- }()

	switch e := expr.(type) {
	case *unaryExpr:
		switch e.op {
		case "typeof":
			var val jsValue
			if id, ok := e.expr.(*idExpr); ok && env.owner(id.name) == nil && !r.source.hasDefinition(id.name) && r.builtin(id.name) == nil {
				val = jsUndefined
			} else {
				val = r.eval(e.expr, env)
			}
			switch val.(type) {
			case jsUndefinedType:
				return jsStrASCII("undefined")
			case jsString, linearString:
				return jsStrASCII("string")
			case jsNumber, linearNumber:
				return jsStrASCII("number")
			case jsBoolean:
				return jsStrASCII("boolean")
			case *jsFunction, *jsNative:
				return jsStrASCII("function")
			default:
				return jsStrASCII("object")
			}
		case "delete":
			target, ok := e.expr.(*memberExpr)
			if !ok {
				unsupported("Unsupported delete target")
			}
			obj := r.eval(target.target, env)
			rawKey := r.eval(target.key, env)
			if r.analysis != nil {
				if _, isLin := rawKey.(linearValue); isLin {
					linearReject("input-dependent delete position")
				}
			}
			o, isObj := obj.(*jsObject)
			a, isArr := obj.(*jsArray)
			if !isObj && !isArr {
				unsupported("Unsupported delete target")
			}
			key := r.stringValue(rawKey)
			r.tick(len(key))
			kStr := u16ToKey(key)
			if isObj {
				delete(o.fields, kStr)
			} else {
				if i, ok := parseArrayIndex(key); ok && i < len(a.values) {
					a.values[i] = jsHole
				} else if a.fields != nil {
					delete(a.fields, kStr)
				}
			}
			return jsTrue
		case "void":
			r.eval(e.expr, env)
			return jsUndefined
		case "!":
			return jsBoolean{val: !jsTruth(r.eval(e.expr, env))}
		case "~":
			return jsNumber{val: float64(^r.int32(r.eval(e.expr, env)))}
		case "+":
			return jsNumber{val: r.number(r.eval(e.expr, env))}
		case "-":
			return jsNumber{val: -r.number(r.eval(e.expr, env))}
		default:
			unsupported("Unsupported unary operator " + e.op)
		}
	case *binaryExpr:
		switch e.op {
		case "=":
			return r.assign(e.left, env, false, func(jsValue) jsValue { return r.eval(e.right, env) })
		case "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "<<=", ">>=", ">>>=":
			op := e.op[:len(e.op)-1]
			return r.assign(e.left, env, true, func(old jsValue) jsValue { return r.binary(op, old, r.eval(e.right, env)) })
		case "&&":
			l := r.eval(e.left, env)
			if jsTruth(l) {
				return r.eval(e.right, env)
			}
			return l
		case "||":
			l := r.eval(e.left, env)
			if jsTruth(l) {
				return l
			}
			return r.eval(e.right, env)
		case "??":
			l := r.eval(e.left, env)
			if l == jsNull || l == jsUndefined {
				return r.eval(e.right, env)
			}
			return l
		case ",":
			r.eval(e.left, env)
			return r.eval(e.right, env)
		default:
			return r.binary(e.op, r.eval(e.left, env), r.eval(e.right, env))
		}
	case *conditionalExpr:
		if jsTruth(r.eval(e.test, env)) {
			return r.eval(e.yes, env)
		}
		return r.eval(e.no, env)
	case *memberExpr:
		return r.property(r.eval(e.target, env), r.eval(e.key, env))
	case *callExpr:
		var self jsValue = jsUndefined
		var fn jsValue
		if mem, ok := e.fn.(*memberExpr); ok {
			self = r.eval(mem.target, env)
			key := r.eval(mem.key, env)
			if !e.construct {
				if ks, ok := key.(jsString); ok && u16EqualASCII(ks.val, "call") {
					_, isFn := self.(*jsFunction)
					_, isNat := self.(*jsNative)
					if isFn || isNat {
						if len(e.args) == 0 {
							return r.invoke(self, jsUndefined, nil, false, nil)
						}
						recv := r.eval(e.args[0], env)
						return r.invoke(self, recv, r.evalArgs(e.args, env, 1), false, nil)
					}
				}
			}
			method := r.property(self, key)
			if method == jsUndefined {
				if ks, ok := key.(jsString); ok {
					kStr := u16ToKey(ks.val)
					_, isStr := self.(jsString)
					_, isArr := self.(*jsArray)
					_, isNat := self.(*jsNative)
					_, isLinStr := self.(linearString)
					if (isStr || isArr || isNat || (r.analysis != nil && isLinStr)) &&
						isIdentifierASCII(kStr) && kStr != "NaN" && kStr != "Infinity" && kStr != "undefined" {
						unsupported("Unsupported built-in method '" + kStr + "'")
					}
				}
			}
			fn = method
		} else {
			fn = r.eval(e.fn, env)
		}
		args := r.evalArgs(e.args, env, 0)
		if e.construct {
			if _, ok := fn.(*jsNative); !ok {
				unsupported("Only built-in transform constructors are supported")
			}
			return r.invoke(fn, jsUndefined, args, true, nil)
		}
		return r.invoke(fn, self, args, false, nil)
	case *updateExpr:
		var old float64
		val := r.assign(e.target, env, true, func(cur jsValue) jsValue {
			old = r.number(cur)
			if e.op == "++" {
				return jsNumber{val: old + 1}
			}
			return jsNumber{val: old - 1}
		})
		if e.prefix {
			return val
		}
		return jsNumber{val: old}
	case *arrayExpr:
		items := make([]jsValue, len(e.items))
		for i, it := range e.items {
			items[i] = r.eval(it, env)
		}
		return r.makeArray(items)
	case *objectExpr:
		r.allocate(len(e.items))
		fields := make(map[string]jsValue, len(e.items))
		for _, it := range e.items {
			fields[it.key] = r.eval(it.val, env)
		}
		return &jsObject{fields: fields}
	case *functionExpr:
		r.allocate(1)
		return &jsFunction{code: e, env: env}
	default:
		panic("leaf expression in evalComplex")
	}
	return jsUndefined
}

func (r *jsRuntime) evalArgs(args []exprNode, env *jsEnv, start int) []jsValue {
	n := len(args) - start
	if n <= 0 {
		return nil
	}
	out := make([]jsValue, n)
	for i := 0; i < n; i++ {
		out[i] = r.eval(args[start+i], env)
	}
	return out
}

func (r *jsRuntime) makeFunction(code *functionExpr) *jsFunction {
	return &jsFunction{code: code, env: r.global}
}

func (r *jsRuntime) expression(expr exprNode, values map[string]jsValue) jsValue {
	env := newEnv(r.global, nil)
	if len(values) > 0 {
		em := env.ensureEntries()
		for k, v := range values {
			em[k] = v
		}
	}
	return r.eval(expr, env)
}

func (r *jsRuntime) functionEnv(fn *jsFunction, self jsValue, args []jsValue, reuse *jsEnv) *jsEnv {
	if reuse == nil {
		r.allocate(len(fn.code.slots))
	}
	r.tick(len(fn.code.slots))
	r.tick(len(fn.code.parameterSlots))
	env := reuse
	if env == nil {
		env = newEnv(fn.env, fn.code.slots)
	} else {
		for i := range env.slots {
			env.slots[i] = jsUndefined
		}
	}
	env.slots[fn.code.thisSlot] = self
	for i, slot := range fn.code.parameterSlots {
		if i < len(args) {
			env.slots[slot] = args[i]
		} else {
			env.slots[slot] = jsUndefined
		}
	}
	if fn.code.usesArguments {
		env.slots[fn.code.argumentsSlot] = r.makeArray(args)
	}
	if fn.code.nameSlot >= 0 {
		env.slots[fn.code.nameSlot] = fn
	}
	return env
}

func (r *jsRuntime) invoke(fn, self jsValue, args []jsValue, construct bool, reuse *jsEnv) jsValue {
	r.tick(1)
	r.allocate(len(args))
	r.calls++
	if r.calls > 64 {
		r.calls--
		unsupported("Call depth limit exceeded")
	}
	defer func() { r.calls-- }()

	switch f := fn.(type) {
	case *jsNative:
		if (construct && !f.constructible) || (!construct && !f.callable) {
			unsupported("Unsupported built-in constructor/call")
		}
		if r.analysis != nil {
			anyLin := false
			if _, ok := self.(linearValue); ok {
				anyLin = true
			}
			if !anyLin {
				for _, a := range args {
					if _, ok := a.(linearValue); ok {
						anyLin = true
						break
					}
				}
			}
			if anyLin {
				r.symbolicContext()
			}
			switch f {
			case stringMethods["split"]:
				if ls, ok := self.(linearString); ok {
					return r.analysis.split(r, ls, args)
				}
			case arrayMethods["indexOf"]:
				if len(args) > 0 {
					if _, ok := args[0].(linearValue); ok {
						return r.analysis.indexOf(r, self, args)
					}
				}
				if arr, ok := self.(*jsArray); ok {
					for _, it := range arr.values {
						r.tick(1)
						if _, ok := it.(linearValue); ok {
							linearReject("search of symbolic array")
						}
					}
				}
			case stringMethods["toString"], stringMethods["valueOf"]:
				if ls, ok := self.(linearString); ok {
					return ls
				}
			}
			movesValues := f == arrayMethods["push"] || f == arrayMethods["unshift"] ||
				(f == arrayMethods["splice"] && !anyLinearUpTo2(args)) ||
				(f == arrayMethods["forEach"] && (len(args) == 0 || !isLinearVal(args[0])))
			if anyLin && !movesValues && f != callMethod && f != applyMethod {
				linearReject("unsupported symbolic native " + f.functionName)
			}
		}
		return f.invoke(r, self, args)
	case *jsFunction:
		env := r.functionEnv(f, self, args, reuse)
		if r.analysis == nil && r.expressionDepth <= 245 && f.code.hotCharPlan != nil && f.code.hotCharPlan.execute(r, env) {
			return jsUndefined
		}
		var body *blockStmt
		if len(args) >= 2 {
			n0, ok0 := args[0].(jsNumber)
			n1, ok1 := args[1].(jsNumber)
			if ok0 && ok1 {
				key := makeDispatchKey(f.code, n0.val, n1.val)
				if b, ok := r.dispatch[key]; ok {
					body = b
				} else if r.specializedBodies != nil {
					if b, ok := r.specializedBodies[key]; ok {
						body = b
					} else if len(r.specializedBodies) < 256 {
						b := specialize(f.code, n0.val, n1.val, r)
						r.specializedBodies[key] = b
						body = b
					}
				}
			}
		}
		if body == nil {
			body = f.code.body
		}
		flow := r.exec(body, env)
		switch flow.kind {
		case completionJumped:
			unsupported("Invalid or unsupported jump from transform function")
		case completionReturned:
			return flow.value
		}
		return jsUndefined
	default:
		panic(newJsThrownName("TypeError"))
	}
}

func isLinearVal(v jsValue) bool {
	_, ok := v.(linearValue)
	return ok
}

func anyLinearUpTo2(args []jsValue) bool {
	lim := len(args)
	if lim > 2 {
		lim = 2
	}
	for i := 0; i < lim; i++ {
		if isLinearVal(args[i]) {
			return true
		}
	}
	return false
}

func (r *jsRuntime) copyTemplate(val jsValue) jsValue {
	switch v := val.(type) {
	case *jsArray:
		r.allocate(len(v.values))
		out := make([]jsValue, len(v.values))
		for i, it := range v.values {
			out[i] = r.copyTemplate(it)
		}
		return &jsArray{values: out}
	case *jsObject:
		r.allocate(len(v.fields))
		out := make(map[string]jsValue, len(v.fields))
		for k, it := range v.fields {
			out[k] = r.copyTemplate(it)
		}
		return &jsObject{fields: out, builtin: v.builtin}
	case *jsFunction:
		r.allocate(1)
		return &jsFunction{code: v.code, env: r.global}
	default:
		return val
	}
}

func (r *jsRuntime) exec(stmt stmtNode, env *jsEnv) completion {
	r.tick(1)
	switch s := stmt.(type) {
	case *blockStmt:
		for _, sub := range s.statements {
			flow := r.exec(sub, env)
			if flow.kind != completionNormal {
				return flow
			}
		}
	case *expressionStmt:
		r.eval(s.expr, env)
	case *varsStmt:
		r.tick(len(s.items))
		for _, it := range s.items {
			if it.init != nil {
				val := r.eval(it.init, env)
				target := env.owner(it.name)
				if target == nil {
					target = env
				}
				target.set(it.name, val)
			}
		}
	case *ifStmt:
		if jsTruth(r.eval(s.test, env)) {
			return r.exec(s.yes, env)
		}
		if s.no != nil {
			return r.exec(s.no, env)
		}
		return normalCompletion
	case *returnStmt:
		if s.expr == nil {
			return completion{kind: completionReturned, value: jsUndefined}
		}
		return completion{kind: completionReturned, value: r.eval(s.expr, env)}
	case *throwStmt:
		panic(&jsThrown{value: r.eval(s.expr, env)})
	case *loopStmt:
		if s.init != nil {
			r.exec(s.init, env)
		}
		first := true
		for (s.doFirst && first) || s.test == nil || jsTruth(r.eval(s.test, env)) {
			r.tick(1)
			first = false
			flow := r.exec(s.body, env)
			if flow.kind == completionJumped && !flow.hasLabel {
				if !flow.isContinue {
					break
				}
			} else if flow.kind != completionNormal {
				return flow
			}
			if s.update != nil {
				r.eval(s.update, env)
			}
		}
	case *jumpStmt:
		if s.isContinue && s.hasLabel {
			unsupported("Labeled continue is unsupported")
		}
		return completion{kind: completionJumped, isContinue: s.isContinue, label: s.label, hasLabel: s.hasLabel}
	case *labelStmt:
		flow := r.exec(s.body, env)
		if flow.kind != completionJumped || !flow.hasLabel || flow.label != s.name || flow.isContinue {
			return flow
		}
	case *tryStmt:
		return r.execTry(s, env)
	case *switchStmt:
		val := r.eval(s.expr, env)
		start := -1
		for i, c := range s.cases {
			r.tick(1)
			if c.key != nil && r.equal(val, r.eval(c.key, env), true) {
				start = i
				break
			}
		}
		if start < 0 {
			for i, c := range s.cases {
				r.tick(1)
				if c.key == nil {
					start = i
					break
				}
			}
		}
		if start >= 0 {
			for i := start; i < len(s.cases); i++ {
				r.tick(1)
				for _, sub := range s.cases[i].statements {
					flow := r.exec(sub, env)
					if flow.kind == completionJumped && !flow.isContinue && !flow.hasLabel {
						return normalCompletion
					}
					if flow.kind != completionNormal {
						return flow
					}
				}
			}
		}
	}
	return normalCompletion
}

func (r *jsRuntime) execTry(s *tryStmt, env *jsEnv) (result completion) {
	var pending *jsThrown
	runBodyAndCatch := func() (flow completion) {
		defer func() {
			if rec := recover(); rec != nil {
				jt, ok := rec.(*jsThrown)
				if !ok {
					// UnsupportedPlayerError and linearNFailure are NOT JavaScript exceptions.
					panic(rec)
				}
				if s.handler == nil {
					pending = jt
					flow = normalCompletion
					return
				}
				catchEnv := newEnv(env, nil)
				catchEnv.ensureEntries()[s.catchName] = jt.value
				r.handlers++
				defer func() {
					r.handlers--
					if rec2 := recover(); rec2 != nil {
						if jt2, ok2 := rec2.(*jsThrown); ok2 {
							pending = jt2
							flow = normalCompletion
							return
						}
						panic(rec2)
					}
				}()
				flow = r.exec(s.handler, catchEnv)
			}
		}()
		return r.exec(s.body, env)
	}
	flow := runBodyAndCatch()
	finalFlow := normalCompletion
	if s.finalizer != nil {
		finalFlow = r.exec(s.finalizer, env)
	}
	if finalFlow.kind != completionNormal {
		return finalFlow
	}
	if pending != nil {
		panic(pending)
	}
	return flow
}

func (r *jsRuntime) assign(expr exprNode, env *jsEnv, read bool, compute func(jsValue) jsValue) jsValue {
	switch target := expr.(type) {
	case *idExpr:
		if target.slot >= 0 {
			slots := env.frame.slots
			old := jsUndefined
			if read {
				old = slots[target.slot]
			}
			res := compute(old)
			slots[target.slot] = res
			return res
		}
		owner := env.owner(target.name)
		if owner == nil {
			_, inP := r.parsed[target.name]
			if inP || r.source.hasDefinition(target.name) {
				r.resolve(target.name)
				owner = r.global
			} else {
				unsupported("Assignment to undeclared '" + target.name + "'")
			}
		}
		old := jsUndefined
		if read {
			old, _ = owner.get(target.name)
		}
		res := compute(old)
		owner.set(target.name, res)
		return res
	case *memberExpr:
		obj := r.eval(target.target, env)
		rawKey := r.eval(target.key, env)
		if r.analysis != nil && isLinearVal(rawKey) {
			linearReject("input-dependent write position")
		}
		if obj == jsNull || obj == jsUndefined {
			if !read {
				compute(jsUndefined)
			}
			panic(newJsThrownName("TypeError"))
		}
		var key jsValue
		if _, ok := numericIndex(rawKey); ok {
			key = rawKey
		} else {
			key = jsString{val: r.stringValue(rawKey)}
		}
		old := jsUndefined
		if read {
			old = r.property(obj, key)
		}
		res := compute(old)
		if arr, ok := obj.(*jsArray); ok {
			if i, ok := numericIndex(key); ok {
				r.setIndex(arr, i, res)
				return res
			}
		}
		r.set(obj, u16ToKey(jsValueText(key)), res)
		return res
	default:
		unsupported("Invalid assignment target")
		return jsUndefined
	}
}

func (r *jsRuntime) set(obj jsValue, key string, val jsValue) {
	r.tick(len(u16FromKey(key)))
	switch o := obj.(type) {
	case *jsObject:
		if _, ok := o.fields[key]; !ok {
			r.allocate(1)
		}
		o.fields[key] = val
	case *jsArray:
		if key == "length" {
			length := r.number(val)
			if math.IsNaN(length) || length < 0 || length != math.Floor(length) {
				panic(newJsThrownName("RangeError"))
			}
			if length > 65_536 {
				unsupported("Array size limit exceeded")
			}
			size := int(length)
			if size > len(o.values) {
				r.allocate(size - len(o.values))
				for len(o.values) < size {
					o.values = append(o.values, jsHole)
				}
			} else {
				o.values = o.values[:size]
			}
		} else {
			if num, err := strconv.ParseInt(key, 10, 64); err == nil && num >= 65_536 && num <= 4_294_967_294 && key == strconv.FormatInt(num, 10) {
				unsupported("Array index limit exceeded")
			}
			if i, ok := parseArrayIndexKey(key); ok {
				r.setIndex(o, i, val)
			} else {
				if o.fields == nil {
					o.fields = make(map[string]jsValue)
				}
				if _, ok := o.fields[key]; !ok {
					r.allocate(1)
				}
				o.fields[key] = val
			}
		}
	case jsNullType, jsUndefinedType:
		panic(newJsThrownName("TypeError"))
	default:
		unsupported("Unsupported property assignment")
	}
}

func (r *jsRuntime) setIndex(arr *jsArray, i int, val jsValue) {
	if i >= 65_536 {
		unsupported("Array index limit exceeded")
	}
	if i >= len(arr.values) {
		r.allocate(i + 1 - len(arr.values))
		for len(arr.values) <= i {
			arr.values = append(arr.values, jsHole)
		}
	}
	arr.values[i] = val
}

func numericIndex(key jsValue) (int, bool) {
	n, ok := key.(jsNumber)
	if !ok || math.IsNaN(n.val) || n.val < 0 || n.val >= 65_536 {
		return 0, false
	}
	i := int(n.val)
	if float64(i) != n.val {
		return 0, false
	}
	return i, true
}

func (r *jsRuntime) property(obj, key jsValue) jsValue {
	if r.analysis != nil && isLinearVal(key) {
		r.symbolicContext()
		return r.analysis.lookup(r, obj, key)
	}
	if obj == jsNull || obj == jsUndefined {
		panic(newJsThrownName("TypeError"))
	}
	if i, ok := numericIndex(key); ok {
		switch o := obj.(type) {
		case *jsArray:
			r.tick(1)
			if i >= len(o.values) || o.values[i] == jsHole {
				return jsUndefined
			}
			return o.values[i]
		case jsString:
			r.tick(1)
			if i < len(o.val) {
				return jsString{val: u16Single(o.val[i])}
			}
			return jsUndefined
		}
	}
	return r.get(obj, u16ToKey(r.stringValue(key)))
}

func (r *jsRuntime) get(obj jsValue, key string) jsValue {
	r.tick(len(u16FromKey(key)) + 1)
	if obj == jsNull || obj == jsUndefined {
		panic(newJsThrownName("TypeError"))
	}
	_, isFn := obj.(*jsFunction)
	_, isNat := obj.(*jsNative)
	if (isFn || isNat) && key == "call" {
		return callMethod
	}
	if (isFn || isNat) && key == "apply" {
		return applyMethod
	}
	if n, ok := obj.(*jsNative); ok {
		if v, ok := n.fields[key]; ok {
			return v
		}
		unsupported("Unsupported built-in property '" + key + "'")
	}
	if f, ok := obj.(*jsFunction); ok {
		switch key {
		case "length":
			return jsNumber{val: float64(len(f.code.params))}
		case "name", "prototype", "constructor", "bind", "caller", "arguments", "toString", "valueOf":
			unsupported("Unsupported function property '" + key + "'")
		default:
			return jsUndefined
		}
	}
	if o, ok := obj.(*jsObject); ok {
		if v, ok := o.fields[key]; ok {
			return v
		}
		switch key {
		case "toString":
			return objectToString
		case "valueOf":
			return objectValueOf
		default:
			if o.builtin != "" {
				unsupported("Unsupported " + o.builtin + "." + key)
			}
			return jsUndefined
		}
	}
	if a, ok := obj.(*jsArray); ok {
		if key == "length" {
			return jsNumber{val: float64(len(a.values))}
		}
		if i, ok := parseArrayIndexKey(key); ok {
			if i >= len(a.values) || a.values[i] == jsHole {
				return jsUndefined
			}
			return a.values[i]
		}
		if a.fields != nil {
			if v, ok := a.fields[key]; ok {
				return v
			}
		}
		if m, ok := arrayMethods[key]; ok {
			return m
		}
		return jsUndefined
	}
	if s, ok := obj.(jsString); ok {
		if key == "length" {
			return jsNumber{val: float64(len(s.val))}
		}
		if i, ok := parseArrayIndexKey(key); ok {
			if i < len(s.val) {
				return jsString{val: u16Single(s.val[i])}
			}
			return jsUndefined
		}
		if m, ok := stringMethods[key]; ok {
			return m
		}
		return jsUndefined
	}
	if ls, ok := obj.(linearString); ok {
		if key == "length" {
			return jsNumber{val: float64(len(ls.refs))}
		}
		if i, ok := parseArrayIndexKey(key); ok {
			if i < len(ls.refs) {
				return linearString{refs: []int{ls.refs[i]}}
			}
			return jsUndefined
		}
		if m, ok := stringMethods[key]; ok {
			return m
		}
		return jsUndefined
	}
	if _, ok := obj.(linearNumber); ok {
		linearReject("symbolic numeric property")
	}
	if key == "toString" {
		_, isNum := obj.(jsNumber)
		_, isBool := obj.(jsBoolean)
		if isNum || isBool {
			return newNative(nil, false, true, "toString", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
				if isBool {
					if _, ok := self.(jsBoolean); !ok {
						panic(newJsThrownName("TypeError"))
					}
				} else {
					if _, ok := self.(jsNumber); !ok {
						panic(newJsThrownName("TypeError"))
					}
				}
				if len(a) > 0 && r.number(a[0]) != 10 {
					unsupported("Unsupported number radix")
				}
				return jsString{val: jsValueText(self)}
			})
		}
	}
	if _, ok := obj.(*jsDate); ok {
		unsupported("Unsupported date property '" + key + "'")
	}
	if _, ok := obj.(*jsRegexValue); ok {
		unsupported("Unsupported regex operation '" + key + "'")
	}
	return jsUndefined
}

func (r *jsRuntime) binary(op string, left, right jsValue) jsValue {
	if r.analysis != nil && (isLinearVal(left) || isLinearVal(right)) {
		r.symbolicContext()
		return r.analysis.binary(r, op, left, right)
	}
	return r.rawBinary(op, left, right)
}

func (r *jsRuntime) rawBinary(op string, left, right jsValue) jsValue {
	switch op {
	case "+":
		_, ld := left.(*jsDate)
		_, rd := right.(*jsDate)
		if ld || rd {
			unsupported("Default date coercion is unsupported")
		}
		a := r.primitive(left, hintDefault)
		b := r.primitive(right, hintDefault)
		_, aStr := a.(jsString)
		_, bStr := b.(jsString)
		if aStr || bStr {
			x := jsValueText(a)
			y := jsValueText(b)
			if r.handlers > 0 && r.analysis != nil {
				r.analysis.handlerAddition(len(x), jsString{val: y})
			}
			if r.analysis == nil && r.handlers > 0 && r.hasChallenge && u16Equal(y, r.challenge) && len(x) > 0 {
				unsupported("Transform entered an exception fallback")
			}
			if int64(len(x))+int64(len(y)) > 65_536 {
				unsupported("String size limit exceeded")
			}
			return r.makeString(u16Concat(x, y))
		}
		return jsNumber{val: r.number(a) + r.number(b)}
	case "-":
		return jsNumber{val: r.number(left) - r.number(right)}
	case "*":
		return jsNumber{val: r.number(left) * r.number(right)}
	case "/":
		return jsNumber{val: r.number(left) / r.number(right)}
	case "%":
		return jsNumber{val: math.Mod(r.number(left), r.number(right))}
	case "**":
		return jsNumber{val: jsPow(r.number(left), r.number(right))}
	case "^":
		return jsNumber{val: float64(r.int32(left) ^ r.int32(right))}
	case "&":
		return jsNumber{val: float64(r.int32(left) & r.int32(right))}
	case "|":
		return jsNumber{val: float64(r.int32(left) | r.int32(right))}
	case "<<":
		return jsNumber{val: float64(r.int32(left) << uint32(r.int32(right)&31))}
	case ">>":
		return jsNumber{val: float64(r.int32(left) >> uint32(r.int32(right)&31))}
	case ">>>":
		return jsNumber{val: float64(uint32(r.int32(left)) >> uint32(r.int32(right)&31))}
	case "==":
		return jsBoolean{val: r.equal(left, right, false)}
	case "!=":
		return jsBoolean{val: !r.equal(left, right, false)}
	case "===":
		return jsBoolean{val: r.equal(left, right, true)}
	case "!==":
		return jsBoolean{val: !r.equal(left, right, true)}
	case "<", ">", "<=", ">=":
		a := r.primitive(left, hintNumber)
		b := r.primitive(right, hintNumber)
		sa, okA := a.(jsString)
		sb, okB := b.(jsString)
		if okA && okB {
			minLen := len(sa.val)
			if len(sb.val) < minLen {
				minLen = len(sb.val)
			}
			r.tick(minLen)
			cmp := u16Compare(sa.val, sb.val)
			switch op {
			case "<":
				return jsBoolean{val: cmp < 0}
			case ">":
				return jsBoolean{val: cmp > 0}
			case "<=":
				return jsBoolean{val: cmp <= 0}
			default:
				return jsBoolean{val: cmp >= 0}
			}
		}
		x := r.number(a)
		y := r.number(b)
		switch op {
		case "<":
			return jsBoolean{val: x < y}
		case ">":
			return jsBoolean{val: x > y}
		case "<=":
			return jsBoolean{val: x <= y}
		default:
			return jsBoolean{val: x >= y}
		}
	case "in":
		o, isObj := right.(*jsObject)
		arr, isArr := right.(*jsArray)
		if !isObj && !isArr {
			if isRuntimeObject(right) {
				unsupported("Unsupported right-hand side of in")
			}
			panic(newJsThrownName("TypeError"))
		}
		keyU16 := r.stringValue(left)
		r.tick(len(keyU16))
		key := u16ToKey(keyU16)
		if isObj {
			if _, ok := o.fields[key]; ok || key == "toString" || key == "valueOf" {
				return jsTrue
			}
			_, unsup := unsupportedObjectProperties[key]
			if o.builtin != "" || unsup {
				unsupported("Unsupported object property presence")
			}
			return jsFalse
		}
		if key == "length" {
			return jsTrue
		}
		if arr.fields != nil {
			if _, ok := arr.fields[key]; ok {
				return jsTrue
			}
		}
		if _, ok := arrayMethods[key]; ok {
			return jsTrue
		}
		_, uObj := unsupportedObjectProperties[key]
		_, uArr := unsupportedArrayProperties[key]
		if uObj || uArr {
			unsupported("Unsupported array property presence")
		}
		if i, ok := parseArrayIndex(keyU16); ok && i < len(arr.values) && arr.values[i] != jsHole {
			return jsTrue
		}
		return jsFalse
	default:
		unsupported("Unsupported operator '" + op + "'")
		return jsUndefined
	}
}

func (r *jsRuntime) builtin(name string) jsValue {
	switch name {
	case "undefined":
		return jsUndefined
	case "NaN":
		return jsNumber{val: math.NaN()}
	case "Infinity":
		return jsNumber{val: math.Inf(1)}
	case "String":
		return stringConstructor
	case "Number":
		return numberConstructor
	case "Date":
		return newNative(nil, true, false, "", func(rt *jsRuntime, _ jsValue, a []jsValue) jsValue {
			rt.allocate(1)
			if len(a) == 0 {
				unsupported("Only constant ISO dates are supported")
			}
			s, ok := a[0].(jsString)
			if !ok {
				unsupported("Only constant ISO dates are supported")
			}
			key := u16ToKey(s.val)
			if t, ok := rt.dates[key]; ok {
				return &jsDate{time: t}
			}
			if t, ok := rt.constantDates[key]; ok {
				return &jsDate{time: t}
			}
			t := parseISODate(key)
			if len(rt.constantDates) < 256 {
				rt.constantDates[key] = t
			}
			return &jsDate{time: t}
		})
	case "Math":
		return mathObject
	case "Array":
		return arrayConstructor
	case "Error", "TypeError", "RangeError":
		errName := name
		return newNative(nil, true, true, "", func(rt *jsRuntime, _ jsValue, a []jsValue) jsValue {
			msg := u16str(nil)
			if len(a) > 0 && a[0] != jsUndefined {
				msg = rt.stringValue(a[0])
			}
			return &jsObject{
				fields: map[string]jsValue{
					"name":    jsStrASCII(errName),
					"message": jsString{val: msg},
				},
				builtin: "Error",
			}
		})
	case "Object":
		return objectConstructor
	default:
		return nil
	}
}

var (
	unsupportedObjectProperties = map[string]struct{}{
		"constructor": {}, "__proto__": {}, "hasOwnProperty": {}, "isPrototypeOf": {},
		"propertyIsEnumerable": {}, "toLocaleString": {}, "__defineGetter__": {},
		"__defineSetter__": {}, "__lookupGetter__": {}, "__lookupSetter__": {},
	}
	unsupportedArrayProperties = map[string]struct{}{
		"at": {}, "concat": {}, "copyWithin": {}, "entries": {}, "every": {}, "fill": {},
		"filter": {}, "find": {}, "findIndex": {}, "findLast": {}, "findLastIndex": {},
		"flat": {}, "flatMap": {}, "includes": {}, "keys": {}, "lastIndexOf": {}, "map": {},
		"reduce": {}, "reduceRight": {}, "some": {}, "sort": {}, "toReversed": {},
		"toSorted": {}, "toSpliced": {}, "values": {}, "with": {},
	}
	latin1Chars = func() [256]jsString {
		var arr [256]jsString
		for i := 0; i < 256; i++ {
			arr[i] = jsString{val: u16Single(uint16(i))}
		}
		return arr
	}()

	callMethod        *jsNative
	applyMethod       *jsNative
	objectToString    *jsNative
	objectValueOf     *jsNative
	stringConstructor *jsNative
	numberConstructor *jsNative
	arrayConstructor  *jsNative
	objectConstructor *jsNative
	mathObject        *jsObject
	arrayMethods      map[string]*jsNative
	stringMethods     map[string]*jsNative
)

func argOrUndef(a []jsValue, i int) jsValue {
	if i < len(a) {
		return a[i]
	}
	return jsUndefined
}

func requireArray(self jsValue) *jsArray {
	arr, ok := self.(*jsArray)
	if !ok {
		unsupported("Unsupported array method receiver")
	}
	return arr
}

func stringReceiver(r *jsRuntime, self jsValue) u16str {
	if self == jsNull || self == jsUndefined {
		panic(newJsThrownName("TypeError"))
	}
	return r.stringValue(self)
}

func init() {
	callMethod = newNative(nil, false, true, "call", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
		recv := jsUndefined
		var rest []jsValue
		if len(a) > 0 {
			recv = a[0]
			rest = a[1:]
		}
		return r.invoke(self, recv, rest, false, nil)
	})

	applyMethod = newNative(nil, false, true, "apply", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
		var args jsValue = jsUndefined
		if len(a) > 1 {
			args = a[1]
		}
		var items []jsValue
		if args != jsNull && args != jsUndefined {
			arr, ok := args.(*jsArray)
			if !ok {
				panic(newJsThrownName("TypeError"))
			}
			items = arr.values
		}
		r.tick(len(items))
		r.allocate(len(items))
		copied := make([]jsValue, len(items))
		for i, it := range items {
			if it == jsHole {
				copied[i] = jsUndefined
			} else {
				copied[i] = it
			}
		}
		recv := jsUndefined
		if len(a) > 0 {
			recv = a[0]
		}
		return r.invoke(self, recv, copied, false, nil)
	})

	objectToString = newNative(nil, false, true, "toString", func(_ *jsRuntime, self jsValue, _ []jsValue) jsValue {
		o, ok := self.(*jsObject)
		if !ok {
			unsupported("Unsupported object method receiver")
		}
		if o.builtin == "Error" {
			unsupported("Default Error string coercion is unsupported")
		}
		tag := o.builtin
		if tag == "" {
			tag = "Object"
		}
		return jsStrASCII("[object " + tag + "]")
	})

	objectValueOf = newNative(nil, false, true, "valueOf", func(_ *jsRuntime, self jsValue, _ []jsValue) jsValue {
		switch self.(type) {
		case *jsArray, *jsObject:
			return self
		default:
			unsupported("Primitive object boxing is unsupported")
			return jsUndefined
		}
	})

	stringConstructor = newNative(map[string]jsValue{
		"fromCharCode": newNative(nil, false, true, "", func(r *jsRuntime, _ jsValue, a []jsValue) jsValue {
			r.tick(len(a))
			if len(a) == 1 {
				code := uint16(r.int32(a[0]))
				r.allocate(1)
				if code < 256 {
					return latin1Chars[code]
				}
				return jsString{val: u16Single(code)}
			}
			out := make(u16str, len(a))
			for i, v := range a {
				out[i] = uint16(r.int32(v))
			}
			return r.makeString(out)
		}),
	}, false, true, "", func(r *jsRuntime, _ jsValue, a []jsValue) jsValue {
		if len(a) == 0 {
			return r.makeString(nil)
		}
		return r.makeString(r.stringValue(a[0]))
	})

	numberConstructor = newNative(map[string]jsValue{
		"isNaN": newNative(nil, false, true, "", func(_ *jsRuntime, _ jsValue, a []jsValue) jsValue {
			if len(a) == 0 {
				return jsFalse
			}
			n, ok := a[0].(jsNumber)
			return jsBoolean{val: ok && math.IsNaN(n.val)}
		}),
		"isFinite": newNative(nil, false, true, "", func(_ *jsRuntime, _ jsValue, a []jsValue) jsValue {
			if len(a) == 0 {
				return jsFalse
			}
			n, ok := a[0].(jsNumber)
			return jsBoolean{val: ok && !math.IsNaN(n.val) && !math.IsInf(n.val, 0)}
		}),
	}, false, true, "", func(r *jsRuntime, _ jsValue, a []jsValue) jsValue {
		if len(a) == 0 {
			return jsNumber{val: 0}
		}
		return jsNumber{val: r.number(a[0])}
	})

	arrayConstructor = newNative(map[string]jsValue{
		"isArray": newNative(nil, false, true, "", func(_ *jsRuntime, _ jsValue, a []jsValue) jsValue {
			if len(a) == 0 {
				return jsFalse
			}
			_, ok := a[0].(*jsArray)
			return jsBoolean{val: ok}
		}),
	}, true, true, "", func(r *jsRuntime, _ jsValue, a []jsValue) jsValue {
		if len(a) == 1 {
			if _, isNum := a[0].(jsNumber); isNum {
				n := r.number(a[0])
				if math.IsNaN(n) || n != math.Floor(n) || n < 0 || n > 65_536 {
					unsupported("Array size limit exceeded")
				}
				sz := int(n)
				r.allocate(sz)
				vals := make([]jsValue, sz)
				for i := range vals {
					vals[i] = jsHole
				}
				return &jsArray{values: vals}
			}
		}
		return r.makeArray(a)
	})

	objectConstructor = newNative(map[string]jsValue{
		"assign": newNative(nil, false, true, "", func(r *jsRuntime, _ jsValue, a []jsValue) jsValue {
			if len(a) == 0 {
				unsupported("Unsupported Object.assign target")
			}
			target, ok := a[0].(*jsObject)
			if !ok {
				unsupported("Unsupported Object.assign target")
			}
			for _, src := range a[1:] {
				if o, ok := src.(*jsObject); ok {
					for k, v := range o.fields {
						r.set(target, k, v)
					}
				} else if src != jsNull && src != jsUndefined {
					unsupported("Unsupported Object.assign source")
				}
			}
			return target
		}),
	}, true, true, "", func(_ *jsRuntime, _ jsValue, a []jsValue) jsValue {
		var val jsValue = jsUndefined
		if len(a) > 0 {
			val = a[0]
		}
		if val == jsNull || val == jsUndefined {
			return &jsObject{fields: make(map[string]jsValue)}
		}
		switch val.(type) {
		case *jsObject, *jsArray, *jsFunction, *jsNative:
			return val
		default:
			unsupported("Primitive object boxing is unsupported")
			return jsUndefined
		}
	})

	// init continuation
	mathObject = func() *jsObject {
		raw := map[string]jsValue{
			"E":       jsNumber{val: 2.718281828459045},
			"LN10":    jsNumber{val: 2.302585092994046},
			"LN2":     jsNumber{val: 0.6931471805599453},
			"LOG10E":  jsNumber{val: 0.4342944819032518},
			"LOG2E":   jsNumber{val: 1.4426950408889634},
			"PI":      jsNumber{val: 3.141592653589793},
			"SQRT1_2": jsNumber{val: 0.7071067811865476},
			"SQRT2":   jsNumber{val: 1.4142135623730951},
			"pow": newNative(nil, false, true, "", func(r *jsRuntime, _ jsValue, a []jsValue) jsValue {
				return jsNumber{val: jsPow(r.number(argOrUndef(a, 0)), r.number(argOrUndef(a, 1)))}
			}),
			"round": newNative(nil, false, true, "", func(r *jsRuntime, _ jsValue, a []jsValue) jsValue {
				return jsNumber{val: jsRound(r.number(argOrUndef(a, 0)))}
			}),
			"log": newNative(nil, false, true, "", func(r *jsRuntime, _ jsValue, a []jsValue) jsValue {
				return jsNumber{val: math.Log(r.number(argOrUndef(a, 0)))}
			}),
			"log2": newNative(nil, false, true, "", func(r *jsRuntime, _ jsValue, a []jsValue) jsValue {
				return jsNumber{val: math.Log2(r.number(argOrUndef(a, 0)))}
			}),
			"sqrt": newNative(nil, false, true, "", func(r *jsRuntime, _ jsValue, a []jsValue) jsValue {
				return jsNumber{val: math.Sqrt(r.number(argOrUndef(a, 0)))}
			}),
			"exp": newNative(nil, false, true, "", func(r *jsRuntime, _ jsValue, a []jsValue) jsValue {
				return jsNumber{val: math.Exp(r.number(argOrUndef(a, 0)))}
			}),
			"sign": newNative(nil, false, true, "", func(r *jsRuntime, _ jsValue, a []jsValue) jsValue {
				n := r.number(argOrUndef(a, 0))
				if math.IsNaN(n) || n == 0 {
					return jsNumber{val: n}
				}
				if n < 0 {
					return jsNumber{val: -1}
				}
				return jsNumber{val: 1}
			}),
			"imul": newNative(nil, false, true, "", func(r *jsRuntime, _ jsValue, a []jsValue) jsValue {
				return jsNumber{val: float64(r.int32(argOrUndef(a, 0)) * r.int32(argOrUndef(a, 1)))}
			}),
			"clz32": newNative(nil, false, true, "", func(r *jsRuntime, _ jsValue, a []jsValue) jsValue {
				return jsNumber{val: float64(bits.LeadingZeros32(uint32(r.int32(argOrUndef(a, 0)))))}
			}),
			"floor": newNative(nil, false, true, "", func(_ *jsRuntime, _ jsValue, a []jsValue) jsValue {
				return jsNumber{val: math.Floor(jsNumberValue(argOrUndef(a, 0)))}
			}),
			"ceil": newNative(nil, false, true, "", func(_ *jsRuntime, _ jsValue, a []jsValue) jsValue {
				return jsNumber{val: math.Ceil(jsNumberValue(argOrUndef(a, 0)))}
			}),
			"abs": newNative(nil, false, true, "", func(_ *jsRuntime, _ jsValue, a []jsValue) jsValue {
				return jsNumber{val: math.Abs(jsNumberValue(argOrUndef(a, 0)))}
			}),
			"trunc": newNative(nil, false, true, "", func(_ *jsRuntime, _ jsValue, a []jsValue) jsValue {
				n := jsNumberValue(argOrUndef(a, 0))
				if math.IsNaN(n) || math.IsInf(n, 0) || n == 0 {
					return jsNumber{val: n}
				}
				if n < 0 {
					return jsNumber{val: math.Ceil(n)}
				}
				return jsNumber{val: math.Floor(n)}
			}),
			"max": newNative(nil, false, true, "", func(_ *jsRuntime, _ jsValue, a []jsValue) jsValue {
				if len(a) == 0 {
					return jsNumber{val: math.Inf(-1)}
				}
				res := math.Inf(-1)
				for _, it := range a {
					v := jsNumberValue(it)
					if math.IsNaN(v) {
						return jsNumber{val: math.NaN()}
					}
					if v > res || (v == 0 && res == 0 && math.Signbit(res) && !math.Signbit(v)) {
						res = v
					}
				}
				return jsNumber{val: res}
			}),
			"min": newNative(nil, false, true, "", func(_ *jsRuntime, _ jsValue, a []jsValue) jsValue {
				if len(a) == 0 {
					return jsNumber{val: math.Inf(1)}
				}
				res := math.Inf(1)
				for _, it := range a {
					v := jsNumberValue(it)
					if math.IsNaN(v) {
						return jsNumber{val: math.NaN()}
					}
					if v < res || (v == 0 && res == 0 && !math.Signbit(res) && math.Signbit(v)) {
						res = v
					}
				}
				return jsNumber{val: res}
			}),
		}
		fields := make(map[string]jsValue, len(raw))
		for k, v := range raw {
			if n, ok := v.(*jsNative); ok {
				fields[k] = n.named(k)
			} else {
				fields[k] = v
			}
		}
		return &jsObject{fields: fields, builtin: "Math"}
	}()

	arrayMethods = map[string]*jsNative{
		"reverse": newNative(nil, false, true, "reverse", func(r *jsRuntime, self jsValue, _ []jsValue) jsValue {
			target := requireArray(self)
			r.tick(len(target.values))
			for i, j := 0, len(target.values)-1; i < j; i, j = i+1, j-1 {
				target.values[i], target.values[j] = target.values[j], target.values[i]
			}
			return target
		}),
		"join": newNative(nil, false, true, "join", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			target := requireArray(self)
			return r.joinArray(target, argOrUndef(a, 0))
		}),
		"toString": newNative(nil, false, true, "toString", func(r *jsRuntime, self jsValue, _ []jsValue) jsValue {
			target := requireArray(self)
			join := r.get(target, "join")
			if isCallable(join) {
				return r.invoke(join, target, nil, false, nil)
			}
			return jsStrASCII("[object Array]")
		}),
		"valueOf": objectValueOf,
		"push": newNative(nil, false, true, "push", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			arr := requireArray(self)
			r.allocate(len(a))
			if len(arr.values)+len(a) > 65_536 {
				unsupported("Array size limit exceeded")
			}
			arr.values = append(arr.values, a...)
			return jsNumber{val: float64(len(arr.values))}
		}),
		"unshift": newNative(nil, false, true, "unshift", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			arr := requireArray(self)
			r.tick(len(arr.values))
			r.allocate(len(a))
			if len(arr.values)+len(a) > 65_536 {
				unsupported("Array size limit exceeded")
			}
			if len(a) > 0 {
				nv := make([]jsValue, len(a)+len(arr.values))
				copy(nv, a)
				copy(nv[len(a):], arr.values)
				arr.values = nv
			}
			return jsNumber{val: float64(len(arr.values))}
		}),
		"pop": newNative(nil, false, true, "pop", func(_ *jsRuntime, self jsValue, _ []jsValue) jsValue {
			arr := requireArray(self)
			if len(arr.values) == 0 {
				return jsUndefined
			}
			v := arr.values[len(arr.values)-1]
			arr.values = arr.values[:len(arr.values)-1]
			if v == jsHole {
				return jsUndefined
			}
			return v
		}),
		"shift": newNative(nil, false, true, "shift", func(r *jsRuntime, self jsValue, _ []jsValue) jsValue {
			arr := requireArray(self)
			if len(arr.values) == 0 {
				return jsUndefined
			}
			r.tick(len(arr.values))
			v := arr.values[0]
			arr.values = arr.values[1:]
			if v == jsHole {
				return jsUndefined
			}
			return v
		}),
		"slice": newNative(nil, false, true, "slice", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			arr := requireArray(self)
			length := len(arr.values)
			var startArg jsValue = jsNumber{val: 0}
			if len(a) > 0 {
				startArg = a[0]
			}
			start := r.relative(startArg, length)
			end := length
			if len(a) >= 2 && a[1] != jsUndefined {
				end = r.relative(a[1], length)
			}
			count := end - start
			if count < 0 {
				count = 0
			}
			r.tick(count)
			return r.arrayRange(arr.values, start, count)
		}),
		"splice": newNative(nil, false, true, "splice", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			arr := requireArray(self)
			length := len(arr.values)
			var startArg jsValue = jsNumber{val: 0}
			if len(a) > 0 {
				startArg = a[0]
			}
			start := r.relative(startArg, length)
			count := 0
			if len(a) == 1 {
				count = length - start
			} else if len(a) >= 2 {
				c := r.integer(a[1])
				if c < 0 {
					c = 0
				}
				if c > length-start {
					c = length - start
				}
				count = c
			}
			added := len(a) - 2
			if added < 0 {
				added = 0
			}
			if length-count+added > 65_536 {
				unsupported("Array size limit exceeded")
			}
			removed := r.arrayRange(arr.values, start, count)
			r.allocate(added)
			r.tick(length)
			if len(arr.values) < length {
				r.allocate(length - len(arr.values))
				for len(arr.values) < length {
					arr.values = append(arr.values, jsHole)
				}
			} else if len(arr.values) > length {
				arr.values = arr.values[:length]
			}
			change := added - count
			switch {
			case count == len(arr.values) && added == 0:
				arr.values = arr.values[:0]
			case count == 1 && added == 0:
				arr.values = append(arr.values[:start], arr.values[start+1:]...)
			case count == 0 && added == 1:
				arr.values = append(arr.values, jsHole)
				copy(arr.values[start+1:], arr.values[start:])
				arr.values[start] = a[2]
			default:
				if change < 0 {
					copy(arr.values[start+added:], arr.values[start+count:])
					arr.values = arr.values[:len(arr.values)+change]
				} else if change > 0 {
					oldLen := len(arr.values)
					for i := 0; i < change; i++ {
						arr.values = append(arr.values, jsHole)
					}
					copy(arr.values[start+count+change:], arr.values[start+count:oldLen])
				}
				for i := 0; i < added; i++ {
					arr.values[start+i] = a[i+2]
				}
			}
			return removed
		}),
		"forEach": newNative(nil, false, true, "forEach", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			target := requireArray(self)
			length := len(target.values)
			callback := argOrUndef(a, 0)
			_, isFn := callback.(*jsFunction)
			_, isNat := callback.(*jsNative)
			if !isFn && !isNat {
				panic(newJsThrownName("TypeError"))
			}
			selfArg := argOrUndef(a, 1)
			var frame *jsEnv
			var cbArgs []jsValue
			for i := 0; i < length; i++ {
				r.tick(1)
				if i < len(target.values) && target.values[i] != jsHole {
					if frame == nil && isFn {
						fn := callback.(*jsFunction)
						if !fn.code.hasClosures && !fn.code.usesArguments {
							r.allocate(len(fn.code.slots))
							r.tick(len(fn.code.slots))
							frame = newEnv(fn.env, fn.code.slots)
						}
					}
					if cbArgs == nil {
						cbArgs = []jsValue{target.values[i], jsNumber{val: float64(i)}, target}
					} else {
						cbArgs[0] = target.values[i]
						cbArgs[1] = jsNumber{val: float64(i)}
					}
					r.invoke(callback, selfArg, cbArgs, false, frame)
				}
			}
			return jsUndefined
		}),
		"indexOf": newNative(nil, false, true, "indexOf", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			arr := requireArray(self)
			length := len(arr.values)
			if length == 0 {
				return jsNumber{val: -1}
			}
			var startArg jsValue = jsNumber{val: 0}
			if len(a) > 1 {
				startArg = a[1]
			}
			start := r.relative(startArg, length)
			search := argOrUndef(a, 0)
			result := -1
			for i := start; i < length; i++ {
				r.tick(1)
				if i < len(arr.values) && arr.values[i] != jsHole && r.equal(arr.values[i], search, true) {
					result = i
					break
				}
			}
			return jsNumber{val: float64(result)}
		}),
	}

	makeSub := func(name string) *jsNative {
		return newNative(nil, false, true, name, func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			value := stringReceiver(r, self)
			var rawStart jsValue = jsNumber{val: 0}
			if len(a) > 0 {
				rawStart = a[0]
			}
			var start int
			if name == "substring" {
				start = clampInt(r.integer(rawStart), 0, len(value))
			} else {
				start = r.relative(rawStart, len(value))
			}
			end := len(value)
			if len(a) >= 2 && a[1] != jsUndefined {
				switch name {
				case "slice":
					end = r.relative(a[1], len(value))
				case "substr":
					cnt := int64(r.integer(a[1]))
					if cnt < 0 {
						cnt = 0
					}
					e := int64(start) + cnt
					if e > int64(len(value)) {
						e = int64(len(value))
					}
					end = int(e)
				default:
					end = clampInt(r.integer(a[1]), 0, len(value))
				}
			}
			if name == "substring" && start > end {
				start, end = end, start
			}
			if end < start {
				end = start
			}
			r.tick(end - start)
			return r.makeString(u16Clone(value[start:end]))
		})
	}

	stringMethods = map[string]*jsNative{
		"split": newNative(nil, false, true, "split", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			value := stringReceiver(r, self)
			if len(a) > 0 {
				if _, isRx := a[0].(*jsRegexValue); isRx {
					unsupported("Regex split is unsupported")
				}
			}
			limit := uint64(4_294_967_295)
			if len(a) >= 2 && a[1] != jsUndefined {
				limit = uint64(r.uint32(a[1]))
			}
			hasSep := len(a) > 0 && a[0] != jsUndefined
			var sep u16str
			if hasSep {
				sep = r.stringValue(a[0])
			}
			if hasSep && len(sep) == 0 {
				sz := uint64(len(value))
				if limit < sz {
					sz = limit
				}
				size := int(sz)
				if size > 65_536 {
					unsupported("Array size limit exceeded")
				}
				parts := make([]jsValue, size)
				for i := 0; i < size; i++ {
					r.tick(2)
					if len(value) == 1 {
						parts[i] = jsString{val: value}
					} else {
						r.allocate(1)
						ch := value[i]
						if ch < 256 {
							parts[i] = latin1Chars[ch]
						} else {
							parts[i] = jsString{val: u16Single(ch)}
						}
					}
				}
				r.allocate(size)
				return &jsArray{values: parts}
			}
			var parts []jsValue
			addPart := func(start, end int) {
				r.tick(end - start + 1)
				if len(parts) >= 65_536 {
					unsupported("Array size limit exceeded")
				}
				if start == 0 && end == len(value) {
					parts = append(parts, jsString{val: value})
				} else {
					r.allocate(end - start)
					parts = append(parts, jsString{val: u16Clone(value[start:end])})
				}
			}
			if limit > 0 {
				if !hasSep {
					addPart(0, len(value))
				} else {
					start := 0
					for uint64(len(parts)) < limit {
						end := r.find(value, sep, start, false)
						if end < 0 {
							addPart(start, len(value))
							break
						}
						addPart(start, end)
						start = end + len(sep)
					}
				}
			}
			r.allocate(len(parts))
			return &jsArray{values: parts}
		}),
		"slice":     makeSub("slice"),
		"substring": makeSub("substring"),
		"substr":    makeSub("substr"),
		"charCodeAt": newNative(nil, false, true, "charCodeAt", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			value := stringReceiver(r, self)
			var idxArg jsValue = jsNumber{val: 0}
			if len(a) > 0 {
				idxArg = a[0]
			}
			i := r.integer(idxArg)
			if i < 0 || i >= len(value) {
				return jsNumber{val: math.NaN()}
			}
			return jsNumber{val: float64(value[i])}
		}),
		"charAt": newNative(nil, false, true, "charAt", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			value := stringReceiver(r, self)
			var idxArg jsValue = jsNumber{val: 0}
			if len(a) > 0 {
				idxArg = a[0]
			}
			i := r.integer(idxArg)
			if i < 0 || i >= len(value) {
				return jsString{}
			}
			return jsString{val: u16Single(value[i])}
		}),
		"indexOf": newNative(nil, false, true, "indexOf", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			value := stringReceiver(r, self)
			search := r.stringValue(argOrUndef(a, 0))
			pos := 0.0
			if len(a) >= 2 && a[1] != jsUndefined {
				pos = r.number(a[1])
			}
			from := clampInt(toIntegerFloat(pos), 0, len(value))
			return jsNumber{val: float64(r.find(value, search, from, false))}
		}),
		"lastIndexOf": newNative(nil, false, true, "lastIndexOf", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			value := stringReceiver(r, self)
			search := r.stringValue(argOrUndef(a, 0))
			pos := math.Inf(1)
			if len(a) >= 2 && a[1] != jsUndefined {
				pos = r.number(a[1])
			}
			from := len(value)
			if !math.IsNaN(pos) {
				from = clampInt(toIntegerFloat(pos), 0, len(value))
			}
			return jsNumber{val: float64(r.find(value, search, from, true))}
		}),
		"startsWith": newNative(nil, false, true, "startsWith", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			value := stringReceiver(r, self)
			if len(a) > 0 {
				if _, isRx := a[0].(*jsRegexValue); isRx {
					panic(newJsThrownName("TypeError"))
				}
			}
			search := r.stringValue(argOrUndef(a, 0))
			r.tick(len(value))
			pos := 0
			if len(a) >= 2 && a[1] != jsUndefined {
				pos = clampInt(r.integer(a[1]), 0, len(value))
			}
			return jsBoolean{val: u16StartsWith(value, search, pos)}
		}),
		"endsWith": newNative(nil, false, true, "endsWith", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			value := stringReceiver(r, self)
			if len(a) > 0 {
				if _, isRx := a[0].(*jsRegexValue); isRx {
					panic(newJsThrownName("TypeError"))
				}
			}
			search := r.stringValue(argOrUndef(a, 0))
			r.tick(len(value))
			pos := len(value)
			if len(a) >= 2 && a[1] != jsUndefined {
				pos = clampInt(r.integer(a[1]), 0, len(value))
			}
			return jsBoolean{val: u16EndsWith(value[:pos], search)}
		}),
		"includes": newNative(nil, false, true, "includes", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			value := stringReceiver(r, self)
			if len(a) > 0 {
				if _, isRx := a[0].(*jsRegexValue); isRx {
					panic(newJsThrownName("TypeError"))
				}
			}
			search := r.stringValue(argOrUndef(a, 0))
			pos := 0
			if len(a) >= 2 && a[1] != jsUndefined {
				pos = clampInt(r.integer(a[1]), 0, len(value))
			}
			return jsBoolean{val: r.find(value, search, pos, false) >= 0}
		}),
		"replace": newNative(nil, false, true, "replace", func(r *jsRuntime, self jsValue, a []jsValue) jsValue {
			return jsString{val: r.replaceString(self, argOrUndef(a, 0), argOrUndef(a, 1))}
		}),
		"toString": newNative(nil, false, true, "toString", func(_ *jsRuntime, self jsValue, _ []jsValue) jsValue {
			s, ok := self.(jsString)
			if !ok {
				panic(newJsThrownName("TypeError"))
			}
			return s
		}),
		"valueOf": newNative(nil, false, true, "valueOf", func(_ *jsRuntime, self jsValue, _ []jsValue) jsValue {
			s, ok := self.(jsString)
			if !ok {
				panic(newJsThrownName("TypeError"))
			}
			return s
		}),
	}
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func jsTruth(val jsValue) bool {
	switch v := val.(type) {
	case jsBoolean:
		return v.val
	case jsNumber:
		return v.val != 0 && !math.IsNaN(v.val)
	case jsString:
		return len(v.val) > 0
	case linearString:
		return len(v.refs) > 0
	case linearNumber:
		linearReject("input-dependent control")
		return false
	case jsNullType, jsUndefinedType, jsHoleType:
		return false
	default:
		return true
	}
}

func jsPrimitive(val jsValue) jsValue {
	switch v := val.(type) {
	case *jsDate:
		return jsNumber{val: v.time}
	case *jsArray:
		unsupported("Implicit array coercion is unsupported")
	case *jsObject:
		unsupported("Implicit object coercion is unsupported")
	case linearValue:
		linearReject("symbolic coercion")
	}
	return val
}

func jsNumberValue(val jsValue) float64 {
	switch v := jsPrimitive(val).(type) {
	case jsNullType:
		return 0
	case jsUndefinedType, jsHoleType:
		return math.NaN()
	case jsNumber:
		return v.val
	case jsBoolean:
		if v.val {
			return 1
		}
		return 0
	case jsString:
		return numericString(v.val)
	default:
		return math.NaN()
	}
}

func parseArrayIndex(key u16str) (int, bool) {
	if len(key) == 0 || len(key) > 10 || (len(key) > 1 && key[0] == '0') {
		return 0, false
	}
	n := int64(0)
	for _, c := range key {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	if n > math.MaxInt32 {
		return 0, false
	}
	return int(n), true
}

func parseArrayIndexKey(key string) (int, bool) {
	if len(key) == 0 || len(key) > 10 || (len(key) > 1 && key[0] == '0') {
		return 0, false
	}
	n := int64(0)
	for i := 0; i < len(key); i++ {
		c := key[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	if n > math.MaxInt32 {
		return 0, false
	}
	return int(n), true
}

func jsValueText(val jsValue) u16str {
	switch v := val.(type) {
	case jsString:
		return v.val
	case jsNullType:
		return u16FromASCII("null")
	case jsUndefinedType:
		return u16FromASCII("undefined")
	case jsBoolean:
		if v.val {
			return u16FromASCII("true")
		}
		return u16FromASCII("false")
	case jsNumber:
		n := v.val
		if math.IsNaN(n) {
			return u16FromASCII("NaN")
		}
		if math.IsInf(n, 1) {
			return u16FromASCII("Infinity")
		}
		if math.IsInf(n, -1) {
			return u16FromASCII("-Infinity")
		}
		if n == 0 {
			return u16FromASCII("0")
		}
		if math.Abs(n) <= 9007199254740991.0 && n == math.Floor(n) {
			return u16FromASCII(strconv.FormatInt(int64(n), 10))
		}
		unsupported("Non-integer number string coercion is unsupported")
		return nil
	case *jsRegexValue:
		unsupported("Regex string coercion requires bounded validation")
		return nil
	case *jsFunction:
		if txt, ok := v.code.sourceText(); ok {
			return txt
		}
		unsupported("Function source text is unavailable")
		return nil
	case *jsNative:
		return u16FromASCII("function " + v.functionName + "() { [native code] }")
	default:
		unsupported("Unsupported string coercion")
		return nil
	}
}

func jsEqual(a, b jsValue, strict bool) bool {
	if sa, ok := a.(jsString); ok {
		if sb, ok := b.(jsString); ok {
			return u16Equal(sa.val, sb.val)
		}
	}
	if na, ok := a.(jsNumber); ok {
		if nb, ok := b.(jsNumber); ok {
			return na.val == nb.val
		}
	}
	if ba, ok := a.(jsBoolean); ok {
		if bb, ok := b.(jsBoolean); ok {
			return ba.val == bb.val
		}
	}
	if !isUnsafelyComparable(a) && !isUnsafelyComparable(b) && a == b {
		return true
	}
	if !strict {
		if a == jsNull || a == jsUndefined || b == jsNull || b == jsUndefined {
			return (a == jsNull || a == jsUndefined) && (b == jsNull || b == jsUndefined)
		}
		if (isObjLikeEq(a) && isPrimLikeEq(b)) || (isObjLikeEq(b) && isPrimLikeEq(a)) {
			unsupported("Implicit object equality coercion is unsupported")
		}
		_, ab := a.(jsBoolean)
		_, bb := b.(jsBoolean)
		_, an := a.(jsNumber)
		_, bn := b.(jsNumber)
		_, as := a.(jsString)
		_, bs := b.(jsString)
		if ab || bb || (an && bs) || (as && bn) {
			return jsNumberValue(a) == jsNumberValue(b)
		}
	}
	return false
}

func isUnsafelyComparable(v jsValue) bool {
	switch v.(type) {
	case jsNumber, jsString, linearString:
		return true
	default:
		return false
	}
}

func isObjLikeEq(v jsValue) bool {
	switch v.(type) {
	case *jsArray, *jsObject, *jsFunction, *jsNative, *jsDate:
		return true
	default:
		return false
	}
}

func isPrimLikeEq(v jsValue) bool {
	switch v.(type) {
	case jsString, jsNumber, jsBoolean:
		return true
	default:
		return false
	}
}

func parseISODate(value string) float64 {
	if len(value) < 20 || len(value) > 29 {
		unsupported("Unsupported date literal")
	}
	// Format: YYYY-MM-DDTHH:MM:SS(.mmm)?(Z|[+-]HH:MM)
	if !allDigitsSlice(value, 0, 4) || value[4] != '-' ||
		!allDigitsSlice(value, 5, 7) || value[7] != '-' ||
		!allDigitsSlice(value, 8, 10) || value[10] != 'T' ||
		!allDigitsSlice(value, 11, 13) || value[13] != ':' ||
		!allDigitsSlice(value, 14, 16) || value[16] != ':' ||
		!allDigitsSlice(value, 17, 19) {
		unsupported("Unsupported date literal")
	}
	pos := 19
	millis := 0
	if pos < len(value) && value[pos] == '.' {
		if pos+4 > len(value) || !allDigitsSlice(value, pos+1, pos+4) {
			unsupported("Unsupported date literal")
		}
		millis = mustAtoi(value[pos+1 : pos+4])
		pos += 4
	}
	zone := value[pos:]
	offset := 0
	if zone == "Z" {
		offset = 0
	} else if len(zone) == 6 && (zone[0] == '+' || zone[0] == '-') &&
		allDigitsSlice(zone, 1, 3) && zone[3] == ':' && allDigitsSlice(zone, 4, 6) {
		zh := mustAtoi(zone[1:3])
		zm := mustAtoi(zone[4:6])
		if zh > 23 || zm > 59 {
			unsupported("Invalid date offset")
		}
		offset = zh*60 + zm
		if zone[0] == '-' {
			offset = -offset
		}
	} else {
		unsupported("Unsupported date literal")
	}
	year := mustAtoi(value[0:4])
	month := mustAtoi(value[5:7])
	day := mustAtoi(value[8:10])
	hour := mustAtoi(value[11:13])
	min := mustAtoi(value[14:16])
	sec := mustAtoi(value[17:19])
	if year < 1900 || year > 2100 || month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || min > 59 || sec > 59 {
		unsupported("Invalid date literal")
	}
	daysBefore := func(y int) int {
		n := y - 1
		return 365*n + n/4 - n/100 + n/400
	}
	feb := 28
	if year%4 == 0 && (year%100 != 0 || year%400 == 0) {
		feb = 29
	}
	months := [12]int{31, feb, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}
	days := daysBefore(year) - daysBefore(1970) + day - 1
	for m := 1; m < month; m++ {
		days += months[m-1]
	}
	return float64(days)*86400000.0 + float64(hour)*3600000.0 + float64(min-offset)*60000.0 + float64(sec)*1000.0 + float64(millis)
}

func allDigitsSlice(s string, start, end int) bool {
	if end > len(s) {
		return false
	}
	for i := start; i < end; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func mustAtoi(s string) int {
	v, _ := strconv.Atoi(s)
	return v
}
