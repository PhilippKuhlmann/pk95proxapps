// Package netplan holds the rules for addresses: networks, pools and the VMID that follows from an IP.
package netplan

import (
	"encoding/binary"
	"fmt"
	"iter"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

var (
	hostname = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)
	bridge   = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,32}$`)
	sshKey   = regexp.MustCompile(`^(ssh-(ed25519|rsa|dss)|ecdsa-sha2-nistp\d+|sk-[a-z0-9@.-]+) [A-Za-z0-9+/=]+( .*)?$`)
	lineEnd  = regexp.MustCompile(`\r\n|\r|\n`)
	dnsSplit = regexp.MustCompile(`[\s,;]+`)
)

func ValidHostname(v string) bool { return len(v) <= 253 && hostname.MatchString(v) }
func ValidBridge(v string) bool   { return bridge.MatchString(v) }

// ValidSSHKeys says whether every line is empty, a comment or a public key.
func ValidSSHKeys(text string, comments bool) bool {
	for _, line := range lineEnd.Split(text, -1) {
		line = strings.TrimSpace(line)
		if line != "" && !(comments && strings.HasPrefix(line, "#")) && !sshKey.MatchString(line) {
			return false
		}
	}
	return true
}

// Lines splits a text field.
func Lines(text string) []string { return lineEnd.Split(text, -1) }

// DNSList splits a list of servers; false when one is no IP address.
func DNSList(v string) ([]string, bool) {
	var out []string
	for _, d := range dnsSplit.Split(v, -1) {
		if d == "" {
			continue
		}
		if a, err := netip.ParseAddr(d); err != nil || a.Zone() != "" {
			return nil, false
		}
		out = append(out, d)
	}
	return out, true
}

func IsIPv4(v string) bool {
	a, err := netip.ParseAddr(v)
	return err == nil && a.Is4()
}

// Network is an IPv4 network.
type Network struct{ netip.Prefix }

// ParseNetwork reads "a.b.c.d/nn"; host bits are dropped, without a prefix it is one address.
func ParseNetwork(v string) (Network, bool) {
	v = strings.TrimSpace(v)
	if !strings.Contains(v, "/") {
		v += "/32"
	}
	p, err := netip.ParsePrefix(v)
	if err != nil || !p.Addr().Is4() {
		return Network{}, false
	}
	return Network{p.Masked()}, true
}

func number(a netip.Addr) uint32 { b := a.As4(); return binary.BigEndian.Uint32(b[:]) }

func address(n uint32) netip.Addr {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], n)
	return netip.AddrFrom4(b)
}

func (n Network) last() uint32 { return number(n.Addr()) | uint32(uint64(1)<<(32-n.Bits())-1) }

// Has says whether an address lies in the network.
func (n Network) Has(ip string) bool {
	a, err := netip.ParseAddr(ip)
	return err == nil && n.Contains(a)
}

// First is the first address for a host.
func (n Network) First() string {
	if n.Bits() >= 31 {
		return n.Addr().String()
	}
	return address(number(n.Addr()) + 1).String()
}

// Pool goes through the addresses for hosts between start and end ("" = no limit).
func (n Network) Pool(start, end string) iter.Seq[string] {
	first, last := uint64(number(n.Addr())), uint64(n.last())
	if n.Bits() < 31 {
		first, last = first+1, last-1
	}
	if IsIPv4(start) {
		first = max(first, uint64(number(netip.MustParseAddr(start))))
	}
	if IsIPv4(end) {
		last = min(last, uint64(number(netip.MustParseAddr(end))))
	}
	return func(yield func(string) bool) {
		for i := first; i <= last; i++ {
			if !yield(address(uint32(i)).String()) {
				return
			}
		}
	}
}

// After says whether a comes after b.
func After(a, b string) bool {
	return number(netip.MustParseAddr(a)) > number(netip.MustParseAddr(b))
}

// CheckHost says why an address is no host of a network, "" when it is one.
func CheckHost(ip, cidr, gateway string) string {
	if !IsIPv4(ip) {
		return "Keine gültige IPv4-Adresse."
	}
	n, ok := ParseNetwork(cidr)
	if !ok {
		return "Das Netz des Profils ist ungültig."
	}
	if !n.Has(ip) {
		return fmt.Sprintf("Die Adresse liegt nicht im Netz %s.", n)
	}
	if a := number(netip.MustParseAddr(ip)); a == number(n.Addr()) || a == n.last() {
		return "Netz- und Broadcast-Adresse sind nicht erlaubt."
	}
	if gateway != "" && ip == gateway {
		return "Das ist die Gateway-Adresse."
	}
	return ""
}

var pattern = regexp.MustCompile(`\{(vlan|o1|o2|o3|o4)(?::0?(\d{1,2})d?)?\}`)

// VMID turns a pattern such as "{vlan}{o4:03}" into the number for an address; 0 when it gives none.
// vlan 0 and ip "" are missing.
func VMID(text, ip string, vlan int) int {
	if text == "" || ip != "" && !IsIPv4(ip) {
		return 0
	}
	failed := false
	out := pattern.ReplaceAllStringFunc(text, func(m string) string {
		part := pattern.FindStringSubmatch(m)
		var value int
		switch {
		case part[1] == "vlan" && vlan != 0:
			value = vlan
		case part[1] != "vlan" && ip != "":
			value = int(netip.MustParseAddr(ip).As4()[part[1][1]-'1'])
		default:
			failed = true
			return ""
		}
		width, _ := strconv.Atoi(part[2])
		return fmt.Sprintf("%0*d", width, value)
	})
	if failed || out == "" || strings.Trim(out, "0123456789") != "" || len(strings.TrimLeft(out, "0")) > 9 {
		return 0
	}
	vmid, err := strconv.Atoi(out)
	if err != nil || vmid < 100 {
		return 0
	}
	return vmid
}
