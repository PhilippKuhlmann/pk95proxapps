package laravel

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// Object is a PHP object with public properties.
type Object struct {
	Class string
	Props []Prop
}

type Prop struct {
	Name  string
	Value any
}

// Serialize writes a value like PHP's serialize(): nil, bool, int, int64, string, map[string]any, Object.
func Serialize(v any) (string, error) {
	var b strings.Builder
	err := serialize(&b, v)
	return b.String(), err
}

func serialize(b *strings.Builder, v any) error {
	switch v := v.(type) {
	case nil:
		b.WriteString("N;")
	case bool:
		n := 0
		if v {
			n = 1
		}
		fmt.Fprintf(b, "b:%d;", n)
	case int:
		fmt.Fprintf(b, "i:%d;", v)
	case int64:
		fmt.Fprintf(b, "i:%d;", v)
	case string:
		fmt.Fprintf(b, "s:%d:\"%s\";", len(v), v)
	case map[string]any:
		fmt.Fprintf(b, "a:%d:{", len(v))
		for _, k := range slices.Sorted(maps.Keys(v)) {
			fmt.Fprintf(b, "s:%d:\"%s\";", len(k), k)
			if err := serialize(b, v[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	case Object:
		fmt.Fprintf(b, "O:%d:\"%s\":%d:{", len(v.Class), v.Class, len(v.Props))
		for _, p := range v.Props {
			fmt.Fprintf(b, "s:%d:\"%s\";", len(p.Name), p.Name)
			if err := serialize(b, p.Value); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("%T lässt sich nicht für PHP schreiben", v)
	}
	return nil
}

var errSerialized = errors.New("keine lesbaren PHP-Daten")

// Unserialize reads what PHP's serialize() wrote: arrays become map[string]any, numbers int64 or float64.
func Unserialize(text string) (any, error) {
	r := phpReader{rest: text}
	v := r.value(0)
	if r.failed || r.rest != "" {
		return nil, errSerialized
	}
	return v, nil
}

type phpReader struct {
	rest   string
	failed bool
}

func (r *phpReader) until(mark string) string {
	out, rest, ok := strings.Cut(r.rest, mark)
	if !ok {
		r.failed = true
		return ""
	}
	r.rest = rest
	return out
}

func (r *phpReader) expect(text string) {
	rest, ok := strings.CutPrefix(r.rest, text)
	if !ok {
		r.failed = true
		return
	}
	r.rest = rest
}

func (r *phpReader) size() int {
	n, err := strconv.Atoi(r.until(":"))
	if err != nil || n < 0 || n > len(r.rest) {
		r.failed = true
		return 0
	}
	return n
}

func (r *phpReader) quoted() string {
	n := r.size()
	r.expect(`"`)
	if r.failed || n > len(r.rest) {
		r.failed = true
		return ""
	}
	out := r.rest[:n]
	r.rest = r.rest[n:]
	r.expect(`"`)
	return out
}

func (r *phpReader) value(depth int) any {
	if r.failed || depth > 50 || len(r.rest) < 2 {
		r.failed = true
		return nil
	}
	kind := r.rest[0]
	if kind == 'N' {
		r.expect("N;")
		return nil
	}
	r.rest = r.rest[1:]
	r.expect(":")
	switch kind {
	case 'b':
		return r.until(";") == "1"
	case 'i':
		n, err := strconv.ParseInt(r.until(";"), 10, 64)
		r.failed = r.failed || err != nil
		return n
	case 'd':
		f, err := strconv.ParseFloat(r.until(";"), 64)
		r.failed = r.failed || err != nil
		return f
	case 's':
		v := r.quoted()
		r.expect(";")
		return v
	case 'a':
		out := map[string]any{}
		for range r.entries() {
			k := r.value(depth + 1)
			out[fmt.Sprint(k)] = r.value(depth + 1)
		}
		r.expect("}")
		return out
	case 'O':
		o := Object{Class: r.quoted()}
		r.expect(":")
		for range r.entries() {
			name, _ := r.value(depth + 1).(string)
			o.Props = append(o.Props, Prop{name, r.value(depth + 1)})
		}
		r.expect("}")
		return o
	}
	r.failed = true
	return nil
}

func (r *phpReader) entries() int {
	n := r.size()
	r.expect("{")
	if r.failed {
		return 0
	}
	return n
}
