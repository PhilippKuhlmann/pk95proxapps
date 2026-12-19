// Package doc reads JSON whose fields are not known beforehand: answers of Proxmox and the columns
// "spec", "secrets" and "result" that PHP wrote. PHP is loose with types, so the getters convert.
package doc

import (
	"bytes"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
)

// Doc is a JSON object. PHP writes an empty one as [], which counts as well.
type Doc map[string]any

// Parse reads a JSON object; numbers keep their exact text.
func Parse(raw []byte) (Doc, error) {
	var d Doc
	return d, d.UnmarshalJSON(raw)
}

func (d *Doc) UnmarshalJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return err
	}
	switch v := v.(type) {
	case nil:
		*d = nil
	case map[string]any:
		*d = v
	case []any:
		*d = listDoc(v)
	default:
		return fmt.Errorf("JSON-Objekt erwartet, nicht %T", v)
	}
	return nil
}

func listDoc(list []any) Doc {
	out := make(Doc, len(list))
	for i, v := range list {
		out[strconv.Itoa(i)] = v
	}
	return out
}

// Scan reads a column; NULL gives nil.
func (d *Doc) Scan(v any) error {
	switch v := v.(type) {
	case nil:
		*d = nil
		return nil
	case string:
		return d.UnmarshalJSON([]byte(v))
	case []byte:
		return d.UnmarshalJSON(v)
	}
	return fmt.Errorf("unerwarteter Spaltentyp %T", v)
}

// Value writes the column; nil becomes NULL.
func (d Doc) Value() (driver.Value, error) {
	if d == nil {
		return nil, nil
	}
	return d.JSON()
}

// JSON is the text of the object.
func (d Doc) JSON() (string, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(map[string]any(d))
	return strings.TrimSpace(b.String()), err
}

// With is a copy with more fields.
func (d Doc) With(more Doc) Doc {
	out := make(Doc, len(d)+len(more))
	maps.Copy(out, d)
	maps.Copy(out, more)
	return out
}

// Has says whether the key is there, also with null.
func (d Doc) Has(key string) bool { _, ok := d[key]; return ok }

// Str is the value as text, "" for null and for anything that is no single value.
func (d Doc) Str(key string) string { return Text(d[key]) }

// Text writes a single value the way PHP casts it to a string.
func Text(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		if v {
			return "1"
		}
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

// Int is the value as a whole number, 0 when it is none.
func (d Doc) Int(key string) int {
	n, _ := d.IntOK(key)
	return n
}

// IntOK also says whether there was a number.
func (d Doc) IntOK(key string) (int, bool) {
	f := d.Float(key)
	if f == nil {
		return 0, false
	}
	return int(*f), true
}

// Float is the value as a number, nil when it is none.
func (d Doc) Float(key string) *float64 {
	if _, isBool := d[key].(bool); isBool {
		return nil
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(d.Str(key)), 64)
	if err != nil {
		return nil
	}
	return &f
}

// Bool is the value as PHP sees it: "", "0", 0, null and false are false.
func (d Doc) Bool(key string) bool {
	switch v := d[key].(type) {
	case map[string]any:
		return len(v) > 0
	case []any:
		return len(v) > 0
	}
	t := d.Str(key)
	return t != "" && t != "0"
}

// BoolOr is Bool with a value for a key that is missing or null.
func (d Doc) BoolOr(key string, def bool) bool {
	if d[key] == nil {
		return def
	}
	return d.Bool(key)
}

// Sub is the object under a key, nil when there is none.
func (d Doc) Sub(key string) Doc {
	switch v := d[key].(type) {
	case Doc:
		return v
	case map[string]any:
		return v
	case []any:
		return listDoc(v)
	}
	return nil
}

// Strings is the list of texts under a key.
func (d Doc) Strings(key string) []string {
	var out []string
	switch v := d[key].(type) {
	case []string:
		return v
	case []any:
		for _, e := range v {
			if t := Text(e); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}
