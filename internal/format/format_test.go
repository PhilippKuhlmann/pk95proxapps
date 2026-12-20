package format

import (
	"testing"
	"time"
)

func TestTimes(t *testing.T) {
	winter := time.Date(2026, 11, 10, 8, 55, 7, 0, time.UTC)
	for got, want := range map[string]string{
		DateTime(winter):                       "10.11.2026 09:55",
		DateSeconds(winter):                    "10.11.2026 09:55:07",
		Clock(winter):                          "09:55:07",
		Date(Parse("2026-07-01T23:30:00Z")):    "02.07.2026", // summer time, the next day here
		DateTime(Parse("2026-07-01 10:00:00")): "01.07.2026 12:00",
		Date(Parse("Unsinn")):                  "—",
	} {
		if got != want {
			t.Errorf("%s statt %s", got, want)
		}
	}
}

func TestNumbers(t *testing.T) {
	for got, want := range map[string]string{
		Number(1234567.5, 1): "1.234.567,5", Number(-0.01, 1): "0,0", Number(-12, 0): "-12", Number(999, 0): "999",
		Size(512): "512 B", Size(2048): "2,0 KB", Size(5 << 30): "5,0 GB",
		Bytes(2048): "2 KB", Bytes(3.4 * (1 << 20)): "3,4 MB",
		Uptime(90): "1 Min", Uptime(3*3600 + 300): "3 Std 5 Min", Uptime(2*86400 + 3600): "2 T 1 Std",
	} {
		if got != want {
			t.Errorf("%s statt %s", got, want)
		}
	}
}

func TestAgo(t *testing.T) {
	now := time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC)
	for want, at := range map[string]time.Time{
		"vor 1 Sekunde":   now,
		"vor 59 Sekunden": now.Add(-59 * time.Second),
		"vor 1 Minute":    now.Add(-119 * time.Second),
		"vor 23 Stunden":  now.Add(-24*time.Hour + time.Second),
		"vor 1 Tag":       now.Add(-25 * time.Hour),
		"vor 6 Tagen":     now.AddDate(0, 0, -6),
		"vor 2 Wochen":    now.AddDate(0, 0, -20),
		"vor 1 Monat":     now.AddDate(0, 0, -40),
		"vor 11 Monaten":  now.AddDate(0, -11, -5),
		"vor 2 Jahren":    now.AddDate(-2, -3, 0),
		"in 5 Minuten":    now.Add(5 * time.Minute),
	} {
		if got := Ago(at, now); got != want {
			t.Errorf("%q statt %q", got, want)
		}
	}
}

func TestFiguresOfTheTiles(t *testing.T) {
	for got, want := range map[string]string{
		Compact(9999): "9.999", Compact(12345): "12,3 Tsd.", Compact(1200000): "1,2 Mio.", Compact(10000): "10 Tsd.",
		Percent(0): "0 %", Percent(0.04): "<0,1 %", Percent(15): "15 %", Percent(43.57): "43,6 %",
		AnswerTime(0.05): "<0,1 ms", AnswerTime(6.53): "6,5 ms", AnswerTime(120.4): "120 ms", AnswerTime(1250): "1,25 s",
		Traffic(999): "999 B", Traffic(4e6): "4 MB", Traffic(50.4e9): "50,4 GB", Traffic(128e9): "128 GB", Trim(100, 2): "100", Count(48211): "48.211",
	} {
		if got != want {
			t.Errorf("%q statt %q", got, want)
		}
	}
}

func TestSpan(t *testing.T) {
	at := time.Date(2026, 11, 8, 12, 0, 0, 0, Zone)
	for d, want := range map[time.Duration]string{90 * time.Second: "1 Minute", 3 * time.Hour: "3 Stunden", 3 * 24 * time.Hour: "3 Tage", 70 * 24 * time.Hour: "2 Monate"} {
		if got := Span(at, at.Add(d)); got != want {
			t.Errorf("%q statt %q", got, want)
		}
	}
}

// The expected texts are what number_format of PHP 8.4 writes, as in 1.x.
func TestNumberRoundsHalvesLikeBefore(t *testing.T) {
	for _, c := range []struct {
		v        float64
		decimals int
		want     string
	}{{3.15, 1, "3,2"}, {1.005, 2, "1,01"}, {2.5, 0, "3"}, {0.5, 0, "1"}, {2.675, 2, "2,68"}, {1.45, 1, "1,5"}, {-3.15, 1, "-3,2"}, {99.95, 1, "100,0"},
		{0.285, 2, "0,29"}, {5.85, 1, "5,9"}, {4.05, 1, "4,1"}, {2.25, 1, "2,3"}, {3.149, 1, "3,1"}, {0, 2, "0,00"}} {
		if got := Number(c.v, c.decimals); got != c.want {
			t.Errorf("Number(%v, %d) = %q, want %q", c.v, c.decimals, got, c.want)
		}
	}
}
