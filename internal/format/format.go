// Package format writes times and sizes the way the pages show them. Times are stored in UTC and
// only converted here, so summer and winter time never shift stored data.
package format

import (
	"fmt"
	"math"
	"strings"
	"time"
	_ "time/tzdata"
)

// Zone is the display timezone, set once at the start.
var Zone = func() *time.Location {
	z, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		panic(err)
	}
	return z
}()

// Parse reads a time as the apps and the registry send it; zero when it is none.
func Parse(v string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t.In(Zone)
		}
	}
	return time.Time{}
}

func show(t time.Time, layout, none string) string {
	if t.IsZero() {
		return none
	}
	return t.In(Zone).Format(layout)
}

func Date(t time.Time) string        { return show(t, "02.01.2006", "—") }
func DateTime(t time.Time) string    { return show(t, "02.01.2006 15:04", "—") }
func DateSeconds(t time.Time) string { return show(t, "02.01.2006 15:04:05", "—") }
func Clock(t time.Time) string       { return show(t, "15:04:05", "") }

// Number writes 1234567.5 as "1.234.567,5". A half goes up as one reads it, like in 1.x: 3.15 is 3,2, also
// though the computer holds a little less.
func Number(v float64, decimals int) string {
	size, shift := math.Abs(v), math.Pow10(decimals)
	rounded := math.Floor(size * shift)
	if size >= (rounded+0.5)/shift {
		rounded++
	}
	whole, fraction, _ := strings.Cut(fmt.Sprintf("%.*f", decimals, rounded/shift), ".")
	var b strings.Builder
	if v < 0 && strings.Trim(whole+fraction, "0") != "" {
		b.WriteByte('-')
	}
	for i, digit := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(digit)
	}
	if fraction != "" {
		b.WriteString("," + fraction)
	}
	return b.String()
}

// Bytes writes a size with whole kilobytes: "12 KB", "3,4 MB".
func Bytes(n float64) string { return size(n, 2) }

// Size writes a size with one decimal from kilobytes on: "2,0 KB".
func Size(n int64) string { return size(float64(n), 1) }

func size(n float64, whole int) string {
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	i := 0
	for n >= 1024 && i < len(units)-1 {
		n /= 1024
		i++
	}
	decimals := 1
	if i < whole {
		decimals = 0
	}
	return Number(n, decimals) + " " + units[i]
}

// Uptime writes seconds as "3 T 4 Std", "4 Std 5 Min" or "5 Min".
func Uptime(seconds int64) string {
	d, h, m := seconds/86400, seconds%86400/3600, seconds%3600/60
	switch {
	case d > 0:
		return fmt.Sprintf("%d T %d Std", d, h)
	case h > 0:
		return fmt.Sprintf("%d Std %d Min", h, m)
	}
	return fmt.Sprintf("%d Min", m)
}

// DayClock and DayMinute leave the year out, for lists of recent things.
func DayClock(t time.Time) string  { return show(t, "02.01. 15:04:05", "") }
func DayMinute(t time.Time) string { return show(t, "02.01. 15:04", "") }

// Ago writes how long ago a time was, or how soon it will be: "vor 3 Stunden", "in 1 Tag".
func Ago(t, now time.Time) string {
	if t.After(now) {
		return "in " + span(now, t, true)
	}
	return "vor " + span(t, now, true)
}

// Span writes the time between two moments: "3 Tage".
func Span(from, to time.Time) string { return span(from, to, false) }

func span(from, to time.Time, dative bool) string {
	from, to = from.In(Zone), to.In(Zone)
	months := (to.Year()-from.Year())*12 + int(to.Month()) - int(from.Month())
	for months > 0 && from.AddDate(0, months, 0).After(to) {
		months--
	}
	d := to.Sub(from)
	days := 0
	for days < 31 && !from.AddDate(0, 0, days+1).After(to) {
		days++
	}
	n, one, many := 0, "", "" // "vor 3 Tagen", but "3 Tage"
	switch {
	case months >= 12:
		n, one, many = months/12, "Jahr", "Jahre"
	case months >= 1:
		n, one, many = months, "Monat", "Monate"
	case days >= 7:
		n, one, many = days/7, "Woche", "Wochen"
	case days >= 1:
		n, one, many = days, "Tag", "Tage"
	case d >= time.Hour:
		n, one, many = int(d/time.Hour), "Stunde", "Stunden"
	case d >= time.Minute:
		n, one, many = int(d/time.Minute), "Minute", "Minuten"
	default:
		n, one, many = max(1, int(d/time.Second)), "Sekunde", "Sekunden"
	}
	switch {
	case n == 1:
		many = one
	case dative && !strings.HasSuffix(many, "n"):
		many += "n"
	}
	return fmt.Sprintf("%d %s", n, many)
}

// Millis is a time as the apps send it: milliseconds since 1970.
func Millis(ms int64) time.Time { return time.UnixMilli(ms).In(Zone) }

// Count writes a whole number: "12.345".
func Count(n int64) string { return Number(float64(n), 0) }

// Trim writes up to so many decimals and drops the zeros at the end.
func Trim(v float64, decimals int) string {
	s := Number(v, decimals)
	if strings.Contains(s, ",") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ",")
	}
	return s
}

// Compact writes large numbers short: "12,3 Tsd.", "1,2 Mio.".
func Compact(n float64) string {
	switch {
	case n >= 1e6:
		return Trim(n/1e6, 1) + " Mio."
	case n >= 10000:
		return Trim(n/1e3, 1) + " Tsd."
	}
	return Number(n, 0)
}

// Percent writes a share; a very small one does not become 0.
func Percent(p float64) string {
	switch {
	case p == 0:
		return "0 %"
	case p < 0.1:
		return "<0,1 %"
	}
	return Trim(p, 1) + " %"
}

// AnswerTime writes the milliseconds of an answer: "<0,1 ms", "6,5 ms", "120 ms", "1,25 s".
func AnswerTime(ms float64) string {
	switch {
	case ms < 0.1:
		return "<0,1 ms"
	case ms < 10:
		return Trim(ms, 1) + " ms"
	case ms < 1000:
		return Number(math.Round(ms), 0) + " ms"
	}
	return Trim(ms/1000, 2) + " s"
}

// Traffic writes an amount of data in steps of 1000, as PK95 Proxy does.
func Traffic(n float64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for n >= 1000 && i < len(units)-1 {
		n /= 1000
		i++
	}
	decimals := 0
	if i > 0 && n < 100 {
		decimals = 1
	}
	return Trim(n, decimals) + " " + units[i]
}

// Milliseconds writes a small difference without its sign: "0,412 ms", "12,3 ms", "1,52 s".
func Milliseconds(ms float64) string {
	ms = math.Abs(ms)
	switch {
	case ms < 1:
		return Number(ms, 3) + " ms"
	case ms < 10:
		return Number(ms, 2) + " ms"
	case ms < 1000:
		return Number(ms, 1) + " ms"
	case ms < 60000:
		return Number(ms/1000, 2) + " s"
	}
	s := int64(math.Round(ms / 1000))
	return fmt.Sprintf("%d min %d s", s/60, s%60)
}

// Drift writes how far a clock is off: "+0,412 ms", "−1,20 ms", "–" when nobody knows.
func Drift(ms *float64) string {
	switch {
	case ms == nil:
		return "–"
	case *ms < 0:
		return "−" + Milliseconds(*ms)
	}
	return "+" + Milliseconds(*ms)
}

// Millions writes numbers in full up to a million: "41.230", "1,2 Mio.".
func Millions(n int64) string {
	if n >= 1e6 {
		return Number(float64(n)/1e6, 1) + " Mio."
	}
	return Count(n)
}
