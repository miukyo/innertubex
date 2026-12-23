package quackjs

import (
	"math"
	"slices"
)

type linearNFailure struct {
	message string
}

func linearReject(reason string) {
	panic(&linearNFailure{message: reason})
}

type linearValue interface {
	jsValue
	isLinearValue()
}

type linearString struct {
	refs []int
}

func (linearString) isJsValue()     {}
func (linearString) isLinearValue() {}

type linearNumber struct {
	ref int
}

func (linearNumber) isJsValue()     {}
func (linearNumber) isLinearValue() {}

type linearNResult struct {
	plan   *linearNPlan
	reason string
}

type linearOpKind uint8

const (
	linInput linearOpKind = iota
	linConst
	linAdd
	linSub
	linMul
	linMod
	linIndex
	linLookup
)

type linearNode struct {
	op     linearOpKind
	a      int
	b      int
	number float64
	table  u16str
}

type unequalGuard struct {
	left  []int
	right []int
}

type linearNPlan struct {
	length     int
	nodes      []linearNode
	output     []int
	unequal    []unequalGuard
	nonNumeric []int
	steps      int
	allocation int
}

func (p *linearNPlan) instructions() int { return len(p.nodes) }

func (p *linearNPlan) execute(input u16str) (u16str, bool) {
	if len(input) != p.length {
		return nil, false
	}
	values := make([]float64, len(p.nodes))
	for i := range p.nodes {
		node := &p.nodes[i]
		switch node.op {
		case linInput:
			values[i] = float64(input[node.a])
		case linConst:
			values[i] = node.number
		case linAdd:
			values[i] = values[node.a] + values[node.b]
		case linSub:
			values[i] = values[node.a] - values[node.b]
		case linMul:
			values[i] = values[node.a] * values[node.b]
		case linMod:
			values[i] = math.Mod(values[node.a], values[node.b])
		case linIndex:
			ch := uint16(toInt32Float(values[node.a]))
			values[i] = float64(u16IndexUnit(node.table, ch, 0))
		case linLookup:
			rank := values[node.a]
			if math.IsNaN(rank) || rank < 0 || rank >= float64(len(node.table)) || rank != math.Trunc(rank) {
				return nil, false
			}
			values[i] = float64(node.table[int(rank)])
		default:
			panic("invalid linear instruction")
		}
	}
	for _, ref := range p.nonNumeric {
		ch := uint16(toInt32Float(values[ref]))
		if (ch >= '0' && ch <= '9') || jsWhitespace(ch) {
			return nil, false
		}
	}
	for _, g := range p.unequal {
		allEq := true
		for i := range g.left {
			if values[g.left[i]] != values[g.right[i]] {
				allEq = false
				break
			}
		}
		if allEq {
			return nil, false
		}
	}
	out := make(u16str, len(p.output))
	for i, ref := range p.output {
		out[i] = uint16(toInt32Float(values[ref]))
	}
	return out, true
}

type linearNAnalysis struct {
	length     int
	nodes      []linearNode
	constants  map[uint64]int
	tableUnits int
	tables     map[string]u16str
	unequal    []unequalGuard
	nonNumeric []int
	guardUnits int
	inputRefs  []int
}

func newLinearNAnalysis(length int) *linearNAnalysis {
	return &linearNAnalysis{
		length:    length,
		constants: make(map[uint64]int),
		tables:    make(map[string]u16str),
	}
}

func (a *linearNAnalysis) add(node linearNode) int {
	if len(a.nodes) >= 20_000 {
		linearReject("symbolic instruction limit")
	}
	a.nodes = append(a.nodes, node)
	return len(a.nodes) - 1
}

func (a *linearNAnalysis) constant(val float64) int {
	bits := math.Float64bits(val)
	if idx, ok := a.constants[bits]; ok {
		return idx
	}
	idx := a.add(linearNode{op: linConst, number: val})
	a.constants[bits] = idx
	return idx
}

func (a *linearNAnalysis) refs(val jsValue) []int {
	switch v := val.(type) {
	case linearString:
		return v.refs
	case jsString:
		if len(v.val) > 65_536 {
			linearReject("symbolic string size")
		}
		out := make([]int, len(v.val))
		for i, ch := range v.val {
			out[i] = a.constant(float64(ch))
		}
		return out
	default:
		linearReject("non-string output")
		return nil
	}
}

func (a *linearNAnalysis) numeric(val jsValue) int {
	switch v := val.(type) {
	case linearNumber:
		return v.ref
	case jsNumber:
		return a.constant(v.val)
	default:
		linearReject("symbolic numeric coercion")
		return 0
	}
}

func (a *linearNAnalysis) input() linearString {
	if a.inputRefs == nil {
		refs := make([]int, a.length)
		for i := 0; i < a.length; i++ {
			refs[i] = a.add(linearNode{op: linInput, a: i})
		}
		a.inputRefs = refs
	}
	return linearString{refs: a.inputRefs}
}

func (a *linearNAnalysis) requireUnequal(left, right []int) {
	if slices.Equal(left, right) {
		linearReject("exception fallback")
	}
	a.guardUnits += len(left) + len(right)
	if len(a.unequal)+len(a.nonNumeric) >= 256 || a.guardUnits > 65_536 {
		linearReject("symbolic guard limit")
	}
	a.unequal = append(a.unequal, unequalGuard{left: left, right: right})
}

func (a *linearNAnalysis) handlerAddition(leftLength int, right jsValue) {
	var rightLength int
	switch v := right.(type) {
	case jsString:
		rightLength = len(v.val)
	case linearString:
		rightLength = len(v.refs)
	default:
		linearReject("handler string coercion")
	}
	if leftLength != 0 && rightLength == a.length {
		a.requireUnequal(a.refs(right), a.input().refs)
	}
}

func stringLengthOf(v jsValue) (int, bool) {
	switch x := v.(type) {
	case linearString:
		return len(x.refs), true
	case jsString:
		return len(x.val), true
	default:
		return 0, false
	}
}

func (a *linearNAnalysis) binary(rt *jsRuntime, op string, leftVal, rightVal jsValue) jsValue {
	if op == "==" || op == "===" || op == "!=" || op == "!==" {
		strict := len(op) == 3
		la, hasLA := stringLengthOf(leftVal)
		lb, hasLB := stringLengthOf(rightVal)
		var equal bool
		switch {
		case leftVal == jsNull || leftVal == jsUndefined || rightVal == jsNull || rightVal == jsUndefined:
			equal = false
		case func() bool {
			ls, ok1 := leftVal.(linearString)
			rs, ok2 := rightVal.(linearString)
			return ok1 && ok2 && slices.Equal(ls.refs, rs.refs)
		}():
			equal = true
		case hasLA && hasLB && la != lb:
			equal = false
		case strict && ((isLinearStr(leftVal) && !hasLB) || (isLinearStr(rightVal) && !hasLA)):
			equal = false
		case strict && ((isLinearNum(leftVal) && !isNumLike(rightVal)) || (isLinearNum(rightVal) && !isNumLike(leftVal))):
			equal = false
		case hasLA && hasLB:
			l := a.refs(leftVal)
			r := a.refs(rightVal)
			a.requireUnequal(l, r)
			equal = false
		default:
			linearReject("input-dependent comparison")
		}
		rt.tick(la + lb)
		if op == "!=" || op == "!==" {
			return jsBoolean{val: !equal}
		}
		return jsBoolean{val: equal}
	}
	_, lStr := stringLengthOf(leftVal)
	_, rStr := stringLengthOf(rightVal)
	if op == "+" && lStr && rStr {
		l := a.refs(leftVal)
		r := a.refs(rightVal)
		if rt.handlingException() {
			a.handlerAddition(len(l), rightVal)
		}
		rt.allocate(len(l) + len(r))
		combined := make([]int, len(l)+len(r))
		copy(combined, l)
		copy(combined[len(l):], r)
		return linearString{refs: combined}
	}
	var linOp linearOpKind
	switch op {
	case "+":
		linOp = linAdd
	case "-":
		linOp = linSub
	case "*":
		linOp = linMul
	case "%":
		linOp = linMod
	default:
		linearReject("input-dependent operator " + op)
	}
	return linearNumber{ref: a.add(linearNode{op: linOp, a: a.numeric(leftVal), b: a.numeric(rightVal)})}
}

func isLinearStr(v jsValue) bool {
	_, ok := v.(linearString)
	return ok
}

func isLinearNum(v jsValue) bool {
	_, ok := v.(linearNumber)
	return ok
}

func isNumLike(v jsValue) bool {
	switch v.(type) {
	case linearNumber, jsNumber:
		return true
	default:
		return false
	}
}

func (a *linearNAnalysis) primitiveArrayNaN(rt *jsRuntime, arr *jsArray) bool {
	if !rt.plainArrayNumberContext() || len(arr.values) == 0 {
		return false
	}
	if _, ok := arr.fields["valueOf"]; ok {
		return false
	}
	if _, ok := arr.fields["toString"]; ok {
		return false
	}
	if _, ok := arr.fields["join"]; ok {
		return false
	}
	var single *linearString
	if len(arr.values) == 1 {
		if ls, ok := arr.values[0].(linearString); ok {
			single = &ls
		}
	}
	if single != nil && len(single.refs) != 1 {
		return false
	}
	size := int64(len(arr.values) - 1)
	for _, item := range arr.values {
		switch x := item.(type) {
		case jsString:
			size += int64(len(x.val))
		case linearString:
			size += int64(len(x.refs))
		case jsHoleType, jsUndefinedType, jsNullType:
		default:
			return false
		}
		if size > 65_536 {
			return false
		}
	}
	if single != nil {
		if len(a.unequal)+len(a.nonNumeric) >= 256 || a.guardUnits+1 > 65_536 {
			linearReject("symbolic guard limit")
		}
		a.guardUnits++
		a.nonNumeric = append(a.nonNumeric, single.refs[0])
	}
	rt.tick(25 + len(arr.values) + int(size))
	rt.allocate(0)
	rt.allocate(0)
	rt.allocate(0)
	rt.allocate(int(size))
	return true
}

func (a *linearNAnalysis) split(rt *jsRuntime, value linearString, args []jsValue) *jsArray {
	if len(args) != 1 {
		linearReject("symbolic split shape")
	}
	sep, ok := args[0].(jsString)
	if !ok || len(sep.val) != 0 {
		linearReject("symbolic split shape")
	}
	size := len(value.refs)
	rt.tick(2 * size)
	if size != 1 {
		for i := 0; i < size; i++ {
			rt.allocate(1)
		}
	}
	rt.allocate(size)
	out := make([]jsValue, size)
	for i := 0; i < size; i++ {
		out[i] = linearString{refs: []int{value.refs[i]}}
	}
	return &jsArray{values: out}
}

func (a *linearNAnalysis) join(rt *jsRuntime, arr *jsArray, separator jsValue) (linearString, bool) {
	hasLin := false
	for _, item := range arr.values {
		if _, ok := item.(linearValue); ok {
			hasLin = true
			break
		}
	}
	if !hasLin {
		return linearString{}, false
	}
	rt.symbolicContext()
	sep, ok := separator.(jsString)
	if !ok || len(sep.val) != 0 {
		linearReject("symbolic join separator")
	}
	rt.tick(len(arr.values))
	var output []int
	for _, item := range arr.values {
		if item == jsHole || item == jsUndefined || item == jsNull {
			continue
		}
		output = append(output, a.refs(item)...)
		if len(output) > 65_536 {
			linearReject("symbolic output size")
		}
	}
	rt.allocate(len(output))
	return linearString{refs: output}, true
}

func (a *linearNAnalysis) alphabet(val jsValue) u16str {
	arr, ok := val.(*jsArray)
	if !ok {
		linearReject("non-array alphabet")
	}
	if len(arr.values) > 256 {
		linearReject("alphabet size")
	}
	table := make(u16str, len(arr.values))
	for i, item := range arr.values {
		s, ok := item.(jsString)
		if !ok || len(s.val) != 1 {
			linearReject("mutable or non-character alphabet")
		}
		table[i] = s.val[0]
	}
	key := u16ToKey(table)
	if existing, ok := a.tables[key]; ok {
		return existing
	}
	a.tableUnits += len(table)
	if a.tableUnits > 65_536 {
		linearReject("symbolic table limit")
	}
	a.tables[key] = table
	return table
}

func allUniqueUnits(s u16str) bool {
	seen := make(map[uint16]struct{}, len(s))
	for _, c := range s {
		if _, dup := seen[c]; dup {
			return false
		}
		seen[c] = struct{}{}
	}
	return true
}

func (a *linearNAnalysis) indexOf(rt *jsRuntime, self jsValue, args []jsValue) linearNumber {
	if len(args) != 1 {
		linearReject("symbolic indexOf arguments")
	}
	value, ok := args[0].(linearString)
	if !ok || len(value.refs) != 1 {
		linearReject("non-character search")
	}
	table := a.alphabet(self)
	rt.tick(len(table))
	ch := a.nodes[value.refs[0]]
	if ch.op == linLookup && u16Equal(ch.table, table) && allUniqueUnits(table) {
		return linearNumber{ref: a.add(linearNode{op: linAdd, a: ch.a, b: a.constant(0)})}
	}
	return linearNumber{ref: a.add(linearNode{op: linIndex, a: value.refs[0], table: table})}
}

func (a *linearNAnalysis) lookup(rt *jsRuntime, self, key jsValue) linearString {
	rank, ok := key.(linearNumber)
	if !ok {
		linearReject("non-numeric lookup")
	}
	table := a.alphabet(self)
	rt.tick(1)
	return linearString{refs: []int{a.add(linearNode{op: linLookup, a: rank.ref, table: table})}}
}

func (a *linearNAnalysis) finish(val jsValue, rt *jsRuntime) linearNResult {
	output := a.refs(val)
	if len(a.nodes)+len(output)+a.tableUnits+a.guardUnits > 8_192 {
		linearReject("plan retained size")
	}
	nodeSteps := int64(0)
	for i := range a.nodes {
		if a.nodes[i].op == linIndex {
			nodeSteps += int64(len(a.nodes[i].table))
		} else {
			nodeSteps++
		}
	}
	steps := int64(rt.chargedSteps()) + nodeSteps + int64(len(output)) + int64(a.guardUnits)
	alloc := int64(rt.chargedAllocation()) + int64(len(a.nodes)) + int64(len(output)) + int64(a.guardUnits) + 2
	if steps > 2_000_000 || alloc > 2_000_000 {
		linearReject("plan resource bound")
	}
	nodesCopy := make([]linearNode, len(a.nodes))
	copy(nodesCopy, a.nodes)
	return linearNResult{
		plan: &linearNPlan{
			length:     a.length,
			nodes:      nodesCopy,
			output:     output,
			unequal:    a.unequal,
			nonNumeric: a.nonNumeric,
			steps:      int(steps),
			allocation: int(alloc),
		},
		reason: "plan",
	}
}
