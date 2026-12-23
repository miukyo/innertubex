package quackjs

// UnsupportedPlayerError reports an unsupported player script, operation, or
// resource budget exhaustion. It is never caught by JavaScript try/catch blocks.
type UnsupportedPlayerError struct {
	Message string
}

func (e *UnsupportedPlayerError) Error() string {
	return e.Message
}

func unsupported(message string) {
	panic(&UnsupportedPlayerError{Message: message})
}

type jsThrown struct {
	value jsValue
}

func newJsThrownName(name string) *jsThrown {
	return &jsThrown{
		value: &jsObject{
			fields:  map[string]jsValue{"name": jsString{val: u16FromASCII(name)}},
			builtin: "Error",
		},
	}
}

type jsValue interface {
	isJsValue()
}

type jsString struct {
	val u16str
}

func (jsString) isJsValue() {}

func jsStrASCII(s string) jsString {
	return jsString{val: u16FromASCII(s)}
}

func jsStrKey(s string) jsString {
	return jsString{val: u16FromKey(s)}
}

type jsNumber struct {
	val float64
}

func (jsNumber) isJsValue() {}

type jsBoolean struct {
	val bool
}

func (jsBoolean) isJsValue() {}

type jsNullType struct{}

func (jsNullType) isJsValue() {}

type jsUndefinedType struct{}

func (jsUndefinedType) isJsValue() {}

type jsHoleType struct{}

func (jsHoleType) isJsValue() {}

var (
	jsNull      jsValue = jsNullType{}
	jsUndefined jsValue = jsUndefinedType{}
	jsHole      jsValue = jsHoleType{}
	jsTrue      jsValue = jsBoolean{val: true}
	jsFalse     jsValue = jsBoolean{val: false}
)

type jsObject struct {
	fields  map[string]jsValue
	builtin string
}

func (*jsObject) isJsValue() {}

type jsArray struct {
	values []jsValue
	fields map[string]jsValue
}

func (*jsArray) isJsValue() {}

type jsFunction struct {
	code *functionExpr
	env  *jsEnv
}

func (*jsFunction) isJsValue() {}

type nativeFn func(r *jsRuntime, self jsValue, args []jsValue) jsValue

type jsNative struct {
	fields        map[string]jsValue
	constructible bool
	callable      bool
	functionName  string
	invoke        nativeFn
}

func (*jsNative) isJsValue() {}

func newNative(fields map[string]jsValue, constructible, callable bool, functionName string, invoke nativeFn) *jsNative {
	var namedFields map[string]jsValue
	if len(fields) > 0 {
		namedFields = make(map[string]jsValue, len(fields))
		for k, v := range fields {
			if n, ok := v.(*jsNative); ok {
				namedFields[k] = n.named(k)
			} else {
				namedFields[k] = v
			}
		}
	}
	return &jsNative{
		fields:        namedFields,
		constructible: constructible,
		callable:      callable,
		functionName:  functionName,
		invoke:        invoke,
	}
}

func (n *jsNative) named(name string) *jsNative {
	if n.functionName != "" {
		return n
	}
	return &jsNative{
		fields:        n.fields,
		constructible: n.constructible,
		callable:      n.callable,
		functionName:  name,
		invoke:        n.invoke,
	}
}

type jsDate struct {
	time float64
}

func (*jsDate) isJsValue() {}

type jsRegexValue struct {
	source u16str
}

func (*jsRegexValue) isJsValue() {}

type completionKind uint8

const (
	completionNormal completionKind = iota
	completionReturned
	completionJumped
)

type completion struct {
	kind       completionKind
	value      jsValue
	isContinue bool
	label      string
	hasLabel   bool
}

var normalCompletion = completion{kind: completionNormal}
