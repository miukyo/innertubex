package quackjs

import "math"

type hotCharacterPlan struct {
	code      *functionExpr
	table     *idExpr
	counter   *idExpr
	pushKey   exprNode
	indexKey  exprNode
	lengthKey exprNode
	steps     int
}

func keySteps(expr exprNode) int {
	if _, ok := expr.(*litExpr); ok {
		return 1
	}
	mem := expr.(*memberExpr)
	if _, ok := mem.key.(*litExpr); ok {
		return 4
	}
	return 6
}

func supportedHotKey(expr exprNode, counter string) bool {
	if lit, ok := expr.(*litExpr); ok {
		_, isStr := lit.value.(jsString)
		return isStr
	}
	mem, ok := expr.(*memberExpr)
	if !ok {
		return false
	}
	tgt, ok := mem.target.(*idExpr)
	if !ok || tgt.name == counter {
		return false
	}
	if lit, ok := mem.key.(*litExpr); ok {
		_, isNum := lit.value.(jsNumber)
		return isNum
	}
	bin, ok := mem.key.(*binaryExpr)
	if !ok || bin.op != "^" {
		return false
	}
	lid, ok := bin.left.(*idExpr)
	if !ok || lid.name == counter {
		return false
	}
	rlit, ok := bin.right.(*litExpr)
	if !ok {
		return false
	}
	_, isNum := rlit.value.(jsNumber)
	return isNum
}

func resolveHotKey(expr exprNode, env *jsEnv) (string, bool) {
	if lit, ok := expr.(*litExpr); ok {
		s, ok := lit.value.(jsString)
		if !ok {
			return "", false
		}
		return u16ToKey(s.val), true
	}
	mem := expr.(*memberExpr)
	tid := mem.target.(*idExpr)
	owner := env.owner(tid.name)
	if owner == nil {
		return "", false
	}
	tv, _ := owner.get(tid.name)
	table, ok := tv.(*jsArray)
	if !ok {
		return "", false
	}
	var number float64
	if lit, ok := mem.key.(*litExpr); ok {
		number = lit.value.(jsNumber).val
	} else {
		bin := mem.key.(*binaryExpr)
		id := bin.left.(*idExpr)
		iOwner := env.owner(id.name)
		if iOwner == nil {
			return "", false
		}
		iv, _ := iOwner.get(id.name)
		val, ok := iv.(jsNumber)
		if !ok {
			return "", false
		}
		rnum := bin.right.(*litExpr).value.(jsNumber).val
		number = float64(toInt32Float(val.val) ^ toInt32Float(rnum))
	}
	if number < 0 || number >= float64(len(table.values)) || number != math.Trunc(number) {
		return "", false
	}
	s, ok := table.values[int(number)].(jsString)
	if !ok {
		return "", false
	}
	return u16ToKey(s.val), true
}

func compileHotCharacterPlan(code *functionExpr) *hotCharacterPlan {
	if len(code.params) != 3 {
		return nil
	}
	seen := map[string]struct{}{}
	for _, p := range code.params {
		if p == "this" || p == "arguments" || (code.hasName && p == code.name) {
			return nil
		}
		if _, dup := seen[p]; dup {
			return nil
		}
		seen[p] = struct{}{}
	}
	if len(code.body.statements) != 1 {
		return nil
	}
	es, ok := code.body.statements[0].(*expressionStmt)
	if !ok {
		return nil
	}
	body, ok := es.expr.(*callExpr)
	if !ok || body.construct || len(body.args) != 1 {
		return nil
	}
	push, ok := body.fn.(*memberExpr)
	if !ok || !exprEqual(push.target, newID("this")) {
		return nil
	}
	assign, ok := body.args[0].(*binaryExpr)
	if !ok || assign.op != "=" || !exprEqual(assign.left, &memberExpr{target: newID(code.params[2]), key: newID(code.params[1])}) {
		return nil
	}
	lookup, ok := assign.right.(*memberExpr)
	if !ok {
		return nil
	}
	table, ok := lookup.target.(*idExpr)
	if !ok || table.slot >= 0 || table.name == "this" {
		return nil
	}
	modulo, ok := lookup.key.(*binaryExpr)
	if !ok || modulo.op != "%" {
		return nil
	}
	length, ok := modulo.right.(*memberExpr)
	if !ok || !exprEqual(length.target, table) {
		return nil
	}
	sum, ok := modulo.left.(*binaryExpr)
	if !ok || sum.op != "+" {
		return nil
	}
	decrement, ok := sum.right.(*updateExpr)
	if !ok || decrement.op != "--" || decrement.prefix {
		return nil
	}
	counter, ok := decrement.target.(*idExpr)
	if !ok || counter.slot >= 0 || counter.name == "this" {
		return nil
	}
	offset, ok := sum.left.(*binaryExpr)
	if !ok || offset.op != "+" || !exprEqual(offset.right, newID(code.params[1])) {
		return nil
	}
	difference, ok := offset.left.(*binaryExpr)
	if !ok || difference.op != "-" {
		return nil
	}
	first, ok := difference.left.(*callExpr)
	if !ok || first.construct || len(first.args) != 1 || !exprEqual(first.args[0], newID(code.params[0])) {
		return nil
	}
	second, ok := difference.right.(*callExpr)
	if !ok || second.construct || len(second.args) != 1 || !exprEqual(second.args[0], &memberExpr{target: newID("this"), key: newID(code.params[1])}) {
		return nil
	}
	index, ok := first.fn.(*memberExpr)
	if !ok {
		return nil
	}
	if !supportedHotKey(push.key, counter.name) || !supportedHotKey(index.key, counter.name) || !supportedHotKey(length.key, counter.name) {
		return nil
	}
	if !exprEqual(index.target, table) || !exprEqual(second.fn, index) {
		return nil
	}
	return &hotCharacterPlan{
		code:      code,
		table:     table,
		counter:   counter,
		pushKey:   push.key,
		indexKey:  index.key,
		lengthKey: length.key,
		steps:     25 + keySteps(push.key) + 2*keySteps(index.key) + keySteps(length.key),
	}
}

func (p *hotCharacterPlan) execute(rt *jsRuntime, env *jsEnv) bool {
	tOwner := env.owner(p.table.name)
	if tOwner == nil {
		return false
	}
	av, _ := tOwner.get(p.table.name)
	alphabet, ok := av.(*jsArray)
	if !ok {
		return false
	}
	cOwner := env.owner(p.counter.name)
	if cOwner == nil {
		return false
	}
	rv, _ := cOwner.get(p.counter.name)
	remNum, ok := rv.(jsNumber)
	if !ok {
		return false
	}
	remaining := remNum.val
	self, ok := env.slots[p.code.thisSlot].(*jsArray)
	if !ok {
		return false
	}
	value, ok := env.slots[p.code.parameterSlots[0]].(jsString)
	if !ok {
		return false
	}
	posVal, ok := env.slots[p.code.parameterSlots[1]].(jsNumber)
	if !ok {
		return false
	}
	position := posVal.val
	target, ok := env.slots[p.code.parameterSlots[2]].(*jsArray)
	if !ok {
		return false
	}
	if len(value.val) != 1 || position < 0 || position >= float64(len(target.values)) || position != math.Trunc(position) {
		return false
	}
	pk, ok1 := resolveHotKey(p.pushKey, env)
	ik, ok2 := resolveHotKey(p.indexKey, env)
	lk, ok3 := resolveHotKey(p.lengthKey, env)
	if !ok1 || !ok2 || !ok3 || pk != "push" || ik != "indexOf" || lk != "length" {
		return false
	}
	if _, has := self.fields["push"]; has {
		return false
	}
	if _, has := alphabet.fields["indexOf"]; has {
		return false
	}
	rt.tick(p.steps)
	pushFn := rt.get(self, "push")
	first := rt.invoke(rt.get(alphabet, "indexOf"), alphabet, []jsValue{value}, false, nil).(jsNumber).val
	second := rt.invoke(rt.get(alphabet, "indexOf"), alphabet, []jsValue{rt.property(self, posVal)}, false, nil).(jsNumber).val
	cOwner.set(p.counter.name, jsNumber{val: remaining - 1})
	length := rt.get(alphabet, "length").(jsNumber).val
	result := rt.property(alphabet, jsNumber{val: math.Mod(first-second+position+remaining, length)})
	target.values[int(position)] = result
	rt.invoke(pushFn, self, []jsValue{result}, false, nil)
	return true
}
