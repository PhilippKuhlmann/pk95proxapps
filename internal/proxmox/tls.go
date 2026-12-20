package proxmox

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Proxmox ships certificates signed by its own cluster CA whose names usually do not contain the
// address people connect to. Instead of switching the check off, the server's public key is pinned:
// the user compares the fingerprint once, and the key is checked in the handshake, before any HTTP
// bytes (and so the API token) are sent.

var validHost = regexp.MustCompile(`^[^\s/]+$`)

// NormalizeURL turns what the user typed into "https://host:port"; the port is 8006 without one.
func NormalizeURL(raw string) (string, error) {
	invalid := &Error{Message: "Ungültige Adresse."}
	text := strings.TrimSpace(raw)
	if l := strings.ToLower(text); !strings.HasPrefix(l, "http://") && !strings.HasPrefix(l, "https://") {
		text = "https://" + text
	}
	u, err := url.Parse(text)
	if err != nil || !validHost.MatchString(u.Hostname()) {
		return "", invalid
	}
	port := u.Port()
	if port == "" {
		port = "8006"
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", invalid
	}
	return "https://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port), nil
}

// Certificate is what a server showed.
type Certificate struct {
	URL         string
	Fingerprint string // SHA-256 of the certificate, "AA:BB:…", as Proxmox shows it
	Pin         string // SHA-256 of the public key, "sha256//…", as stored since 1.0
}

// Inspect connects without a check and reads the certificate the server shows.
func Inspect(ctx context.Context, raw string) (Certificate, error) {
	address, err := NormalizeURL(raw)
	if err != nil {
		return Certificate{}, err
	}
	host := strings.TrimPrefix(address, "https://")
	name, _, _ := net.SplitHostPort(host)
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	config := &tls.Config{InsecureSkipVerify: true} // nothing is sent, the user compares the fingerprint
	if net.ParseIP(name) == nil {
		config.ServerName = name
	}
	conn, err := (&tls.Dialer{Config: config}).DialContext(ctx, "tcp", host)
	if err != nil {
		return Certificate{}, &Error{Message: fmt.Sprintf("Keine Verbindung zu %s (%s)", host, reason(err)), cause: err}
	}
	defer conn.Close()
	peers := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(peers) == 0 {
		return Certificate{}, &Error{Message: "Der Server " + host + " hat kein Zertifikat geliefert."}
	}
	sum := sha256.Sum256(peers[0].Raw)
	return Certificate{URL: address, Fingerprint: FormatFingerprint(hex.EncodeToString(sum[:])), Pin: Pin(peers[0])}, nil
}

// Pin is the hash of the certificate's public key in curl's notation.
func Pin(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return "sha256//" + base64.StdEncoding.EncodeToString(sum[:])
}

var notHex = regexp.MustCompile(`[^0-9A-F]`)

// NormalizeFingerprint leaves only the hex digits.
func NormalizeFingerprint(fp string) string { return notHex.ReplaceAllString(strings.ToUpper(fp), "") }

// FormatFingerprint writes "AA:BB:…".
func FormatFingerprint(fp string) string {
	fp = NormalizeFingerprint(fp)
	var parts []string
	for len(fp) > 2 {
		parts, fp = append(parts, fp[:2]), fp[2:]
	}
	if fp != "" {
		parts = append(parts, fp)
	}
	return strings.Join(parts, ":")
}

// reason is why a connection failed, without the address, which the messages name anyway.
func reason(err error) string {
	var network net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout() {
		return "Zeitüberschreitung"
	}
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		err = op.Err
	}
	return err.Error()
}
