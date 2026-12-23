package quackjs

func (r *jsRuntime) replaceString(receiver, searchValue, replacement jsValue) u16str {
	if receiver == jsNull || receiver == jsUndefined {
		panic(newJsThrownName("TypeError"))
	}
	value := r.replacementString(receiver)
	var regex *boundedRegex
	var search u16str
	if rv, ok := searchValue.(*jsRegexValue); ok {
		regex = newBoundedRegex(r, rv.source)
	} else {
		search = r.replacementString(searchValue)
	}
	_, isFn := replacement.(*jsFunction)
	nat, isNat := replacement.(*jsNative)
	callback := isFn || (isNat && nat.callable)
	// JS coerces a non-callable replacement once, before searching, even when no match exists.
	var template u16str
	if !callback {
		template = r.replacementString(replacement)
	}

	var matches []replaceMatch
	add := func(m replaceMatch) {
		if len(matches) >= 65_536 {
			unsupported("Replacement match limit exceeded")
		}
		r.allocate(3)
		matches = append(matches, m)
	}

	if regex != nil {
		regex.validateInput(value)
		from := 0
		for from <= len(value) {
			r.tick(1)
			m := regex.find(value, from)
			if m == nil {
				break
			}
			add(*m)
			if !regex.global {
				break
			}
			if m.start == m.end {
				from = m.end + 1
			} else {
				from = m.end
			}
		}
	} else {
		needle := search
	searchLoop:
		for start := 0; start <= len(value)-len(needle); start++ {
			r.tick(1)
			for i := 0; i < len(needle); i++ {
				r.tick(1)
				if value[start+i] != needle[i] {
					continue searchLoop
				}
			}
			add(replaceMatch{start: start, end: start + len(needle)})
			break
		}
	}

	if len(matches) == 0 {
		return value
	}
	output := &replacementOutput{runtime: r}
	cursor := 0
	for _, m := range matches {
		r.tick(1)
		output.append(value, cursor, m.start)
		if callback {
			argCount := len(m.captures)/2 + 3
			r.allocate(argCount)
			args := make([]jsValue, 0, argCount)
			args = append(args, jsString{val: r.replacementSlice(value, m.start, m.end)})
			for i := 0; i < len(m.captures); i += 2 {
				r.tick(1)
				start := m.captures[i]
				if start < 0 {
					args = append(args, jsUndefined)
				} else {
					args = append(args, jsString{val: r.replacementSlice(value, start, m.captures[i+1])})
				}
			}
			args = append(args, jsNumber{val: float64(m.start)})
			args = append(args, jsString{val: value})
			output.appendAll(r.replacementString(r.invoke(replacement, jsUndefined, args, false, nil)))
		} else {
			output.substitute(template, value, m)
		}
		cursor = m.end
	}
	output.append(value, cursor, len(value))
	return output.finish()
}

type replacementOutput struct {
	runtime *jsRuntime
	value   u16str
}

func (o *replacementOutput) appendAll(part u16str) {
	o.append(part, 0, len(part))
}

func (o *replacementOutput) append(part u16str, start, end int) {
	size := end - start
	if size > 65_536-len(o.value) {
		unsupported("String size limit exceeded")
	}
	o.runtime.tick(size + 1)
	o.runtime.allocate(size)
	o.value = append(o.value, part[start:end]...)
}

func (o *replacementOutput) finish() u16str {
	o.runtime.tick(len(o.value))
	o.runtime.allocate(len(o.value))
	return o.value
}

func (o *replacementOutput) substitute(template, input u16str, match replaceMatch) {
	i := 0
	for i < len(template) {
		o.runtime.tick(1)
		if template[i] == '$' && i+1 < len(template) {
			next := template[i+1]
			switch {
			case next == '$':
				o.append(template, i, i+1)
				i += 2
			case next == '&':
				o.append(input, match.start, match.end)
				i += 2
			case next == '`':
				o.append(input, 0, match.start)
				i += 2
			case next == '\'':
				o.append(input, match.end, len(input))
				i += 2
			case next >= '0' && next <= '9':
				first := int(next - '0')
				hasSecond := i+2 < len(template) && template[i+2] >= '0' && template[i+2] <= '9'
				two := 0
				if hasSecond {
					two = first*10 + int(template[i+2]-'0')
				}
				count := len(match.captures) / 2
				capture := 0
				step := 2
				if two >= 1 && two <= count {
					capture = two
					step = 3
				} else if first >= 1 && first <= count {
					capture = first
					step = 2
				}
				if capture == 0 {
					o.append(template, i, i+1)
					i++
				} else {
					start := match.captures[(capture-1)*2]
					if start >= 0 {
						o.append(input, start, match.captures[(capture-1)*2+1])
					}
					i += step
				}
			default:
				o.append(template, i, i+1)
				i++
			}
		} else {
			o.append(template, i, i+1)
			i++
		}
	}
}

func (r *jsRuntime) replacementSlice(value u16str, start, end int) u16str {
	r.tick(end - start)
	r.allocate(end - start)
	return u16Clone(value[start:end])
}

func (r *jsRuntime) replacementString(value jsValue) u16str {
	res := r.stringValue(value)
	r.tick(len(res))
	r.allocate(len(res))
	return res
}
