package live

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
)

// field is an exported field with a `live` tag: it travels to the browser and back.
type field struct {
	index   []int
	name    string
	locked  bool   // the browser may not change it
	url     string // name in the address bar, "" = not there
	push    bool   // a change adds a history entry
	except  any    // value that is left out of the address
	hasElse bool
}

// fieldsOf reads the tags of a component:
//
//	Search string `live:"search" url:"q" except:""`
//	AppID  string `live:"appId,locked"`
//
// A field without a live tag never leaves the server.
func fieldsOf(t reflect.Type) []field {
	var out []field
	for _, sf := range reflect.VisibleFields(t) {
		tag, ok := sf.Tag.Lookup("live")
		if !ok {
			continue
		}
		if !sf.IsExported() {
			panic(fmt.Sprintf("live: %s.%s has a live tag but is not exported", t, sf.Name))
		}
		name, opts, _ := strings.Cut(tag, ",")
		f := field{index: sf.Index, name: name, locked: opts == "locked"}
		if u, ok := sf.Tag.Lookup("url"); ok {
			as, mode, _ := strings.Cut(u, ",")
			f.url, f.push = as, mode == "push"
		}
		if e, ok := sf.Tag.Lookup("except"); ok {
			f.hasElse = true
			v, err := coerce(e, sf.Type)
			if err != nil {
				panic(fmt.Sprintf("live: except of %s.%s: %v", t, sf.Name, err))
			}
			f.except = v.Interface()
		}
		out = append(out, f)
	}
	return out
}

// decode reads JSON without turning numbers into floats.
func decode(raw []byte, dst any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(dst)
}

func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// generic turns a Go value into plain JSON values (maps, lists, strings, numbers).
func generic(v reflect.Value) (any, error) {
	if v.Kind() == reflect.Slice && v.IsNil() {
		return []any{}, nil // checkboxes bind to a list, null would be a single value
	}
	if v.Kind() == reflect.Map && v.IsNil() {
		return map[string]any{}, nil
	}
	raw, err := encode(v.Interface())
	if err != nil {
		return nil, err
	}
	var out any
	err = decode(raw, &out)
	return out, err
}

// wrap marks lists and objects the way the browser script expects them: [value, {"s": "arr"}].
func wrap(v any) any {
	switch v := v.(type) {
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = wrap(e)
		}
		return []any{out, map[string]any{"s": "arr"}}
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = wrap(e)
		}
		return []any{out, map[string]any{"s": "arr"}}
	}
	return v
}

func unwrap(v any) any {
	switch v := v.(type) {
	case []any:
		if len(v) == 2 {
			if meta, ok := v[1].(map[string]any); ok && len(meta) == 1 && meta["s"] == "arr" {
				switch inner := v[0].(type) {
				case []any:
					for i := range inner {
						inner[i] = unwrap(inner[i])
					}
					return inner
				case map[string]any:
					for k := range inner {
						inner[k] = unwrap(inner[k])
					}
					return inner
				}
			}
		}
		for i := range v {
			v[i] = unwrap(v[i])
		}
	case map[string]any:
		for k := range v {
			v[k] = unwrap(v[k])
		}
	}
	return v
}

const removed = "__rm__" // the browser's word for a deleted key

// setPath puts value at path ("items.0.name") inside target.
func setPath(target any, path []string, value any) (any, error) {
	if len(path) == 0 {
		return value, nil
	}
	if len(path) > 12 {
		return nil, fmt.Errorf("zu tief verschachtelt")
	}
	key, rest := path[0], path[1:]
	switch t := target.(type) {
	case []any:
		i, err := strconv.Atoi(key)
		if err != nil || i < 0 || i > len(t) {
			return nil, fmt.Errorf("ungültige Stelle %q", key)
		}
		if len(rest) == 0 && value == removed {
			if i < len(t) {
				t = append(t[:i:i], t[i+1:]...)
			}
			return t, nil
		}
		if i == len(t) {
			t = append(t, nil)
		}
		v, err := setPath(t[i], rest, value)
		if err != nil {
			return nil, err
		}
		t[i] = v
		return t, nil
	case map[string]any:
		if len(rest) == 0 && value == removed {
			delete(t, key)
			return t, nil
		}
		v, err := setPath(t[key], rest, value)
		if err != nil {
			return nil, err
		}
		t[key] = v
		return t, nil
	case nil:
		return setPath(map[string]any{}, path, value)
	}
	return nil, fmt.Errorf("%q liegt in keinem Objekt", key)
}

var unmarshalerType = reflect.TypeFor[json.Unmarshaler]()

// coerce turns a JSON value into a Go value of type t. Inputs send everything as text, so "7" fits a
// number and "" is an empty one. What cannot fit is an error, never a silent zero.
func coerce(v any, t reflect.Type) (reflect.Value, error) {
	out := reflect.New(t).Elem()
	if t.Kind() == reflect.Interface && t.NumMethod() == 0 {
		if v != nil {
			out.Set(reflect.ValueOf(v))
		}
		return out, nil
	}
	if reflect.PointerTo(t).Implements(unmarshalerType) {
		raw, err := encode(v)
		if err == nil {
			err = json.Unmarshal(raw, out.Addr().Interface())
		}
		return out, err
	}
	bad := func() (reflect.Value, error) {
		return out, fmt.Errorf("ein Wert vom Typ %T passt nicht zu %s", v, t)
	}
	if v == nil {
		return out, nil
	}
	switch t.Kind() {
	case reflect.Pointer:
		if v == "" && t.Elem().Kind() != reflect.String {
			return out, nil
		}
		inner, err := coerce(v, t.Elem())
		if err != nil {
			return out, err
		}
		out.Set(reflect.New(t.Elem()))
		out.Elem().Set(inner)
	case reflect.String:
		switch v := v.(type) {
		case string:
			out.SetString(v)
		case json.Number:
			out.SetString(v.String())
		case bool:
			if v {
				out.SetString("1")
			}
		default:
			return bad()
		}
	case reflect.Bool:
		switch v := v.(type) {
		case bool:
			out.SetBool(v)
		case string:
			out.SetBool(v != "" && v != "0" && v != "false")
		case json.Number:
			out.SetBool(v.String() != "0")
		default:
			return bad()
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, ok := number(v)
		if !ok || n != math.Trunc(n) || math.Abs(n) > 1<<53 || out.OverflowInt(int64(n)) {
			return bad()
		}
		out.SetInt(int64(n))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, ok := number(v)
		if !ok || n != math.Trunc(n) || n < 0 || n > 1<<53 || out.OverflowUint(uint64(n)) {
			return bad()
		}
		out.SetUint(uint64(n))
	case reflect.Float32, reflect.Float64:
		n, ok := number(v)
		if !ok {
			return bad()
		}
		out.SetFloat(n)
	case reflect.Slice:
		list, ok := v.([]any)
		if !ok {
			return bad()
		}
		out.Set(reflect.MakeSlice(t, len(list), len(list)))
		for i, e := range list {
			item, err := coerce(e, t.Elem())
			if err != nil {
				return out, fmt.Errorf("%d: %w", i, err)
			}
			out.Index(i).Set(item)
		}
	case reflect.Map:
		m, ok := v.(map[string]any)
		if list, isList := v.([]any); isList && len(list) == 0 { // an empty object of PHP
			m, ok = map[string]any{}, true
		}
		if !ok {
			return bad()
		}
		out.Set(reflect.MakeMapWithSize(t, len(m)))
		for k, e := range m {
			key, err := coerce(k, t.Key())
			if err != nil {
				return out, fmt.Errorf("%s: %w", k, err)
			}
			item, err := coerce(e, t.Elem())
			if err != nil {
				return out, fmt.Errorf("%s: %w", k, err)
			}
			out.SetMapIndex(key, item)
		}
	case reflect.Struct:
		m, ok := v.(map[string]any)
		if !ok {
			return bad()
		}
		for _, sf := range reflect.VisibleFields(t) {
			name, _, _ := strings.Cut(sf.Tag.Get("json"), ",")
			if !sf.IsExported() || sf.Anonymous || name == "-" {
				continue
			}
			if name == "" {
				name = sf.Name
			}
			e, ok := m[name]
			if !ok {
				continue
			}
			item, err := coerce(e, sf.Type)
			if err != nil {
				return out, fmt.Errorf("%s: %w", name, err)
			}
			out.FieldByIndex(sf.Index).Set(item)
		}
	default:
		return bad()
	}
	return out, nil
}

func number(v any) (float64, bool) {
	var text string
	switch v := v.(type) {
	case json.Number:
		text = v.String()
	case string:
		if text = strings.TrimSpace(v); text == "" {
			return 0, true
		}
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case float64:
		text = strconv.FormatFloat(v, 'g', -1, 64)
	default:
		return 0, false
	}
	n, err := strconv.ParseFloat(text, 64)
	return n, err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
}
