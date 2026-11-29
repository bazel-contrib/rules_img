package modulefile

import "unsafe"

// Value is the result of evaluating an expression: a string, an int64, a
// bool, nil (None), a []Value (list or tuple), a *DictValue, or Unknown.
type Value any

// Unknown is the value of an expression that can't be evaluated statically,
// such as a call, a comprehension or an unbound name.
type Unknown struct{}

// DictValue is an evaluated dict, keeping the order of its entries.
type DictValue struct {
	Keys   []Value
	Values []Value
}

// Env binds top-level names to values.
type Env map[string]Value

// Eval evaluates x in env. Only literals, names bound in env, and + on
// strings and lists are evaluated; anything else is Unknown.
func Eval(x Expr, env Env) Value {
	switch x := x.(type) {
	case *String:
		return x.Value
	case *Number:
		var n int64
		for _, c := range x.Raw {
			if c < '0' || c > '9' {
				return Unknown{}
			}
			n = n*10 + int64(c-'0')
		}
		return n
	case *Ident:
		switch x.Name {
		case "True":
			return true
		case "False":
			return false
		case "None":
			return nil
		}
		if value, ok := env[x.Name]; ok {
			return value
		}
		return Unknown{}
	case *List:
		return evalElems(x.Elems, env)
	case *Tuple:
		return evalElems(x.Elems, env)
	case *Dict:
		dict := &DictValue{}
		for _, entry := range x.Entries {
			dict.Keys = append(dict.Keys, Eval(entry.Key, env))
			dict.Values = append(dict.Values, Eval(entry.Value, env))
		}
		return dict
	case *Unary:
		value := Eval(x.X, env)
		switch x.Op {
		case "-":
			if n, ok := value.(int64); ok {
				return -n
			}
		case "+":
			if n, ok := value.(int64); ok {
				return n
			}
		case "not":
			if b, ok := value.(bool); ok {
				return !b
			}
		}
		return Unknown{}
	case *Binary:
		if x.Op != "+" {
			return Unknown{}
		}
		left, right := Eval(x.X, env), Eval(x.Y, env)
		switch left := left.(type) {
		case string:
			if right, ok := right.(string); ok {
				return left + right
			}
		case int64:
			if right, ok := right.(int64); ok {
				return left + right
			}
		case []Value:
			if right, ok := right.([]Value); ok {
				return append(append([]Value{}, left...), right...)
			}
		}
		return Unknown{}
	}
	return Unknown{}
}

func evalElems(elems []Expr, env Env) Value {
	values := make([]Value, 0, len(elems))
	for _, elem := range elems {
		values = append(values, Eval(elem, env))
	}
	return values
}

// IsLiteral reports whether x is written out in place, rather than computed or
// taken from a variable: a string, number, True/False/None, or a list, tuple
// or dict of literals. Only literal attribute values can be rewritten in place.
func IsLiteral(x Expr) bool {
	switch x := x.(type) {
	case *String, *Number:
		return true
	case *Ident:
		return x.Name == "True" || x.Name == "False" || x.Name == "None"
	case *Unary:
		return x.Op == "-" && IsLiteral(x.X)
	case *List:
		return allLiteral(x.Elems)
	case *Tuple:
		return allLiteral(x.Elems)
	case *Dict:
		for _, entry := range x.Entries {
			if !IsLiteral(entry.Key) || !IsLiteral(entry.Value) {
				return false
			}
		}
		return true
	}
	return false
}

func allLiteral(elems []Expr) bool {
	for _, elem := range elems {
		if !IsLiteral(elem) {
			return false
		}
	}
	return true
}

// AsString returns value as a string, if it is one.
func AsString(value Value) (string, bool) {
	s, ok := value.(string)
	return s, ok
}

// AsStrings returns value as a list of strings, if it is a list (or tuple) of
// strings.
func AsStrings(value Value) ([]string, bool) {
	list, ok := value.([]Value)
	if !ok {
		return nil, false
	}
	strs := make([]string, 0, len(list))
	for _, elem := range list {
		s, ok := elem.(string)
		if !ok {
			return nil, false
		}
		strs = append(strs, s)
	}
	return strs, true
}

// AsBool returns value as a bool, if it is one.
func AsBool(value Value) (bool, bool) {
	b, ok := value.(bool)
	return b, ok
}

// Bind evaluates the assignment a in env and records the result. Augmented
// assignments are evaluated as x = x <op> value. A tuple or list target
// unpacks the value, binding every name to Unknown unless the value is a list
// of the same length. An assignment to a subscript or attribute mutates a value
// that can't be followed statically, so the variable it belongs to becomes
// Unknown.
//
// An augmented assignment to a list or dict updates it in place, so the other
// names bound to it see the change too: they become Unknown, as do those bound
// to a list or dict that an assignment to a subscript changes.
func (a *Assign) Bind(env Env) {
	value := Eval(a.Value, env)
	if a.Op != "=" {
		op := a.Op[:len(a.Op)-1]
		if ident, ok := a.Target.(*Ident); ok {
			forgetAliases(env, ident.Name, env[ident.Name])
		}
		value = Eval(&Binary{Op: op, X: a.Target, Y: a.Value}, env)
	}
	bind(a.Target, value, env)
}

// forgetAliases makes Unknown every name other than name that is bound to the
// list or dict value (whose contents are about to change). Empty lists can't be
// told apart, and count as the same list.
func forgetAliases(env Env, name string, value Value) {
	for other, bound := range env {
		if other != name && sameContainer(value, bound) {
			env[other] = Unknown{}
		}
	}
}

func sameContainer(a, b Value) bool {
	switch a := a.(type) {
	case []Value:
		b, ok := b.([]Value)
		return ok && unsafe.SliceData(a) == unsafe.SliceData(b)
	case *DictValue:
		b, ok := b.(*DictValue)
		return ok && a == b
	}
	return false
}

func bind(target Expr, value Value, env Env) {
	switch target := target.(type) {
	case *Ident:
		env[target.Name] = value
	case *Tuple:
		unpack(target.Elems, value, env)
	case *List:
		unpack(target.Elems, value, env)
	case *Index:
		mutate(target.X, env)
	case *Dot:
		mutate(target.X, env)
	}
}

func unpack(targets []Expr, value Value, env Env) {
	values, ok := value.([]Value)
	for i, target := range targets {
		if ok && len(values) == len(targets) {
			bind(target, values[i], env)
		} else {
			bind(target, Unknown{}, env)
		}
	}
}

// mutate forgets the value of the variable that x (such as d in d["k"]["j"])
// is part of.
//
// The other names bound to the containers along the way (the dict d, the
// list d["k"]) see the change too, and are forgotten as well.
func mutate(x Expr, env Env) {
	for {
		switch e := x.(type) {
		case *Ident:
			if value, ok := env[e.Name]; ok {
				forgetAliases(env, e.Name, value)
				env[e.Name] = Unknown{}
			}
			return
		case *Index:
			forgetAliases(env, "", Eval(e, env))
			x = e.X
		case *Dot:
			x = e.X
		default:
			return
		}
	}
}

// mutators are the methods of lists and dicts that change them in place.
var mutators = map[string]bool{"append": true, "extend": true, "insert": true, "remove": true, "pop": true, "clear": true, "update": true, "setdefault": true, "popitem": true}

// Bind records what the expression statement s does to env: a call of a
// method that changes a list or dict in place (sources.append(...)) makes the
// list or dict, and every other name bound to it, Unknown.
func (s *ExprStmt) Bind(env Env) {
	call, ok := s.X.(*Call)
	if !ok {
		return
	}
	dot, ok := call.Fn.(*Dot)
	if !ok || !mutators[dot.Name] {
		return
	}
	mutate(dot.X, env)
}
