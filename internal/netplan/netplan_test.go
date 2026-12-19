package netplan

import (
	"slices"
	"testing"
)

func TestVMID(t *testing.T) {
	for _, c := range []struct {
		name, pattern, ip string
		vlan, want        int
	}{
		{"VLAN und letzte Stelle", "{vlan}{o4:03}", "198.51.100.89", 250, 250089},
		{"dritte und letzte Stelle", "{o3}{o4:03}", "198.51.100.89", 250, 100089},
		{"Schreibweise von Python", "{o3}{o4:3d}", "198.51.100.5", 0, 100005},
		{"Beispiel mit 113", "{o3}{o4:03}", "203.0.113.40", 0, 113040},
		{"feste Ziffern", "1{o4:02}", "192.0.2.7", 0, 107},
		{"zu klein", "{o4}", "192.0.2.7", 0, 0},
		{"Text", "abc", "198.51.100.89", 250, 0},
		{"unbekannter Platzhalter", "{o5}{o4}", "198.51.100.89", 250, 0},
		{"VLAN fehlt", "{vlan}{o4:03}", "198.51.100.89", 0, 0},
		{"Adresse fehlt", "{o3}{o4:03}", "", 250, 0},
		{"keine Adresse", "{o3}{o4:03}", "198.51.100", 250, 0},
		{"leer", "", "198.51.100.89", 250, 0},
		{"nur VLAN", "{vlan}00", "", 30, 3000},
	} {
		if got := VMID(c.pattern, c.ip, c.vlan); got != c.want {
			t.Errorf("%s: %d statt %d", c.name, got, c.want)
		}
	}
}

func TestCheckHost(t *testing.T) {
	for ip, want := range map[string]string{
		"192.0.2.50":   "",
		"192.0.2":      "Keine gültige IPv4-Adresse.",
		"198.51.100.1": "Die Adresse liegt nicht im Netz 192.0.2.0/24.",
		"192.0.2.255":  "Netz- und Broadcast-Adresse sind nicht erlaubt.",
		"192.0.2.0":    "Netz- und Broadcast-Adresse sind nicht erlaubt.",
		"192.0.2.1":    "Das ist die Gateway-Adresse.",
	} {
		if got := CheckHost(ip, "192.0.2.0/24", "192.0.2.1"); got != want {
			t.Errorf("%s: %q", ip, got)
		}
	}
}

func TestPool(t *testing.T) {
	n, ok := ParseNetwork("192.0.2.77/24")
	if !ok || n.String() != "192.0.2.0/24" {
		t.Fatal(n, ok)
	}
	got := slices.Collect(n.Pool("192.0.2.250", "192.0.2.255"))
	if !slices.Equal(got, []string{"192.0.2.250", "192.0.2.251", "192.0.2.252", "192.0.2.253", "192.0.2.254"}) {
		t.Fatal(got)
	}
	if got := slices.Collect(n.Pool("", "")); len(got) != 254 || got[0] != "192.0.2.1" {
		t.Fatal(len(got))
	}
}

func TestFields(t *testing.T) {
	for v, want := range map[string]bool{"adguard": true, "a.b-c": true, "-bad": false, "bad_name": false, "": false} {
		if ValidHostname(v) != want {
			t.Error(v)
		}
	}
	const key = "ssh-ed25519 AAAA ich@rechner"
	if !ValidSSHKeys("\r\n"+key+"\n", false) || ValidSSHKeys("# Notiz\n"+key, false) || !ValidSSHKeys("# Notiz\n"+key, true) || ValidSSHKeys(key+"\nkein Schlüssel", true) {
		t.Error("SSH-Schlüssel")
	}
	if got, ok := DNSList("192.0.2.1, 2001:db8::1"); !ok || !slices.Equal(got, []string{"192.0.2.1", "2001:db8::1"}) {
		t.Error(got, ok)
	}
	if _, ok := DNSList("192.0.2.1 nope"); ok {
		t.Error("nope ist kein Server")
	}
}
