package pages

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"

	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"pk95proxapps/internal/live"
	"pk95proxapps/internal/ui"
)

// Host is what the web server offers to the pages. They work with the same API PK95 Core uses, so there is
// one set of rules: what a page may do, what is checked and what stays secret is decided there.
type Host struct {
	Live  *live.Engine
	Env   *ui.Env
	API   http.Handler
	Now   func() time.Time
	Later func(r *http.Request, text string) // a message of success on the page that follows
}

// response is an answer of the API.
type response struct {
	Status int
	Body   bytes.Buffer
	header http.Header
}

func (r *response) Header() http.Header         { return r.header }
func (r *response) WriteHeader(status int)      { r.Status = status }
func (r *response) Write(p []byte) (int, error) { return r.Body.Write(p) }

func (r *response) ok() bool           { return r.Status >= 200 && r.Status < 300 }
func (r *response) into(dst any) error { return json.Unmarshal(r.Body.Bytes(), dst) }

// reason is why the API refused something.
func (r *response) reason() string {
	var body struct {
		Error string `json:"error"`
	}
	if r.into(&body) == nil && body.Error != "" {
		return body.Error
	}
	return fmt.Sprintf("HTTP %d", r.Status)
}

// do calls the API inside the program.
func (h *Host) do(ctx context.Context, method, path string, query url.Values, body any) (*response, error) {
	var sent bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&sent).Encode(body); err != nil {
			return nil, err
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	r, err := http.NewRequestWithContext(ctx, method, path, &sent)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	res := &response{Status: http.StatusOK, header: http.Header{}}
	h.API.ServeHTTP(res, r)
	return res, ctx.Err()
}

// read gets data for the page into dst. Without it there is no page: the error has the HTTP status.
func (h *Host) read(ctx context.Context, path string, query url.Values, dst any) error {
	res, err := h.do(ctx, http.MethodGet, path, query, nil)
	if err != nil {
		return err
	}
	switch {
	case res.ok():
		return res.into(dst)
	case res.Status == http.StatusNotFound:
		return live.Status(http.StatusNotFound, "") // the page for it says so
	}
	return live.Status(res.Status, res.reason())
}

// request is something an action asks for.
type request struct {
	Method, Path string
	Body         any
	Done         string              // message after success, "" = none
	Field        func(string) string // the API's name of a field → the one on the page, nil = "form." before it
	Banner       string              // field that gets the reason instead of a message; named fields speak for themselves
	Refused      func(*response)     // gets the answer when it was no success
}

// send asks the API and reports what went wrong: as a message, and at the fields it names. The answer is nil
// when it did not work.
func (h *Host) send(c *live.Ctx, r request) (*response, error) {
	res, err := h.do(c, r.Method, r.Path, nil, r.Body)
	if err != nil {
		return nil, err
	}
	if forbidden(c, res) {
		return nil, nil
	}
	if !res.ok() {
		var body struct {
			Fields map[string]string `json:"fields"`
		}
		_ = res.into(&body) // without fields the message has to do
		for field, message := range body.Fields {
			name := "form." + field
			if r.Field != nil {
				name = r.Field(field)
			}
			c.Errors.Add(name, message)
		}
		switch {
		case r.Banner == "":
			c.Notice("error", res.reason())
		case len(body.Fields) == 0:
			c.Errors.Add(r.Banner, res.reason())
		}
		if r.Refused != nil {
			r.Refused(res)
		}
		return nil, nil
	}
	if r.Done != "" {
		c.Notice("success", r.Done)
	}
	return res, nil
}

// forbidden says that the demo does not do this.
func forbidden(c *live.Ctx, res *response) bool {
	if res.Status != http.StatusForbidden {
		return false
	}
	c.Notice("error", res.reason())
	return true
}

// notFound reports whether a read failed because the record does not exist (any more).
func notFound(err error) bool {
	return err != nil && live.StatusOf(err) == http.StatusNotFound
}

// explain shows why a read in an action failed; errors of the program itself go on.
func explain(c *live.Ctx, err error) error {
	if live.StatusOf(err) >= http.StatusInternalServerError {
		return err
	}
	c.Notice("error", cmp.Or(err.Error(), "Nicht gefunden"))
	return nil
}

// forget removes the errors of a field and of all below it.
func forget(c *live.Ctx, field string) {
	for name := range c.Errors {
		if name == field || strings.HasPrefix(name, field+".") {
			c.ClearErrors(name)
		}
	}
}

// address puts ids into a path; they may come from the browser.
func address(format string, ids ...string) string {
	safe := make([]any, len(ids))
	for i, id := range ids {
		if id = url.PathEscape(id); strings.Trim(id, ".") == "" {
			id = strings.ReplaceAll(id, ".", "%2E")
		}
		safe[i] = id
	}
	return fmt.Sprintf(format, safe...)
}

// numbered is address for the number of a record.
func numbered(format string, id int64) string { return address(format, strconv.FormatInt(id, 10)) }

// typed are the passwords of a form, the argument of its action: they go straight on and never into a field
// of the page, which the browser keeps.
func typed(args live.Args) map[string]any {
	var out map[string]any
	if err := args.Into(0, &out); err != nil {
		return nil // anything else counts as nothing typed
	}
	return out
}

// ---- numbers in forms --------------------------------------------------------------------------

// num is a number in a form: what stands in the field, also when it is none.
type num string

func (n *num) UnmarshalJSON(raw []byte) error {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		*n = num(text)
		return nil
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err != nil {
		return err
	}
	*n = num(number)
	return nil
}

// whole is the whole number, nil when the field holds none.
func (n num) whole() *int64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(string(n)), 64)
	if err != nil || math.IsNaN(f) || math.Abs(f) > 1<<53 {
		return nil
	}
	whole := int64(f)
	return &whole
}

var digits = regexp.MustCompile(`^-?\d{1,18}$`)

// value is a whole number, or else the text as it was typed: the API then says what is wrong.
func (n num) value() any {
	text := strings.TrimSpace(string(n))
	if !digits.MatchString(text) {
		return text
	}
	whole, _ := strconv.ParseInt(text, 10, 64)
	return whole
}
