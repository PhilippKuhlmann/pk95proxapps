package proxmox_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	. "pk95proxapps/internal/proxmox"
	"pk95proxapps/internal/pvetest"
)

var ctx = context.Background()

func client(t *testing.T, c *pvetest.Cluster) *Client {
	t.Helper()
	out, err := New(Options{URL: "pve.test", TokenID: "proxapps@pve!deploy", TokenSecret: "secret-uuid",
		Pin: "sha256//" + base64.StdEncoding.EncodeToString(make([]byte, 32)), Transport: c})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestParseKV(t *testing.T) {
	for in, want := range map[string]map[string]string{
		"name=eth0, bridge=vmbr0,ip=192.0.2.5/24,gw=192.0.2.1,garbage": {"name": "eth0", "bridge": "vmbr0", "ip": "192.0.2.5/24", "gw": "192.0.2.1"},
		"":      {},
		"a=b=c": {"a": "b=c"},
	} {
		if got := ParseKV(in); !maps.Equal(got, want) {
			t.Errorf("%q: %v", in, got)
		}
	}
}

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		" 192.0.2.10 ":                  "https://192.0.2.10:8006",
		"https://PVE.example.test:443/": "https://pve.example.test:443",
		"http://pve.test":               "https://pve.test:8006",
		"[::1]":                         "https://[::1]:8006",
	} {
		if got, err := NormalizeURL(in); got != want || err != nil {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "https://", "a b", "pve.test:99999", "pve.test:0"} {
		if _, err := NormalizeURL(in); err == nil || err.Error() != "Ungültige Adresse." {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestFingerprint(t *testing.T) {
	if got := NormalizeFingerprint("aa:bb cc-01 zz"); got != "AABBCC01" {
		t.Error(got)
	}
	if got := FormatFingerprint("aabbcc01"); got != "AA:BB:CC:01" {
		t.Error(got)
	}
	if got := FormatFingerprint(""); got != "" {
		t.Error(got)
	}
}

// The pin belongs to the key: a renewed certificate with the same key keeps it.
func TestPinIsTheHashOfTheKey(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pins := map[string]bool{}
	for serial := range int64(2) {
		template := &x509.Certificate{SerialNumber: big.NewInt(serial + 1), Subject: pkix.Name{CommonName: "pve.test"}}
		raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		cert, err := x509.ParseCertificate(raw)
		if err != nil {
			t.Fatal(err)
		}
		pins[Pin(cert)] = true
	}
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(spki)
	if want := "sha256//" + base64.StdEncoding.EncodeToString(sum[:]); len(pins) != 1 || !pins[want] {
		t.Fatal(pins, want)
	}
}

// Against a real TLS server: the right key gets the token, another one never sees a request.
func TestPinIsCheckedBeforeTheTokenIsSent(t *testing.T) {
	var seen []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		w.Write([]byte(`{"data":{"version":"9.0.3"}}`))
	}))
	defer server.Close()

	cert, err := Inspect(ctx, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 0 || !strings.HasPrefix(cert.Pin, "sha256//") || len(cert.Fingerprint) != 95 {
		t.Fatal(seen, cert)
	}
	if sum := sha256.Sum256(server.Certificate().Raw); cert.Fingerprint != strings.ReplaceAll(strings.ToUpper(fmt.Sprintf("% x", sum)), " ", ":") {
		t.Error(cert.Fingerprint)
	}
	get := func(pin string) error {
		c, err := New(Options{URL: server.URL, TokenID: "a@pve!b", TokenSecret: "geheim-0815", Pin: pin, Timeout: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Version(ctx)
		return err
	}
	if err := get("sha256//" + base64.StdEncoding.EncodeToString(make([]byte, 32))); err == nil ||
		err.Error() != "Der TLS-Fingerabdruck des Servers stimmt nicht mit dem gespeicherten überein." {
		t.Fatal(err)
	}
	if len(seen) != 0 {
		t.Fatal("der Token ging an einen fremden Server")
	}
	if err := get(cert.Pin); err != nil || !slices.Equal(seen, []string{"PVEAPIToken=a@pve!b=geheim-0815"}) {
		t.Fatal(err, seen)
	}

	// with "verify" a certificate nobody signed is refused
	c, err := New(Options{URL: server.URL, TokenID: "a@pve!b", TokenSecret: "geheim-0815", Verify: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Version(ctx); err == nil || strings.Contains(err.Error(), "geheim") {
		t.Fatal(err)
	}
	if len(seen) != 1 {
		t.Fatal("der Token ging an einen Server ohne gültiges Zertifikat")
	}
}

// An answer that points elsewhere does not get the token there.
func TestNoRedirects(t *testing.T) {
	hits := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Redirect(w, r, "/anderswo", http.StatusFound)
	}))
	defer server.Close()
	cert, err := Inspect(ctx, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(Options{URL: server.URL, TokenID: "a@pve!b", TokenSecret: "x", Pin: cert.Pin})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Version(ctx); err == nil || hits != 1 {
		t.Fatal(err, hits)
	}
}

func TestPinHasToBeOne(t *testing.T) {
	_, err := New(Options{URL: "pve.test", TokenID: "id", TokenSecret: "secret", Pin: "AA:BB"})
	if err == nil || err.Error() != "Kein gültiger TLS-Fingerabdruck hinterlegt." {
		t.Fatal(err)
	}
}

func TestReadsTheCluster(t *testing.T) {
	cluster := pvetest.New()
	c := client(t, cluster)
	if v, err := c.Version(ctx); v != "9.0.3" || err != nil {
		t.Fatal(v, err)
	}
	nodes, err := c.Nodes(ctx)
	if err != nil || len(nodes) != 2 || nodes[0].Node != "pve1" || nodes[1].Status != "offline" || *nodes[0].MaxCPU != 8 {
		t.Fatal(nodes, err)
	}
	storages, err := c.Storages(ctx, "pve1", "rootdir")
	if err != nil || len(storages) != 1 || storages[0].Storage != "local-lvm" {
		t.Fatal(storages, err)
	}
	bridges, err := c.Bridges(ctx, "pve1")
	if err != nil || len(bridges) != 2 || bridges[0].Iface != "vmbr0" || !bridges[1].VLANAware || bridges[1].Comments != "LAN" || bridges[1].CIDR != nil {
		t.Fatal(bridges, err)
	}
	guests, err := c.Guests(ctx)
	if err != nil || len(guests) != 3 || guests[0].VMID != 101 || !guests[2].Template {
		t.Fatal(guests, err)
	}
	call := cluster.Calls("GET /version")[0]
	if call.Header.Get("Authorization") != "PVEAPIToken=proxapps@pve!deploy=secret-uuid" || call.Host != "pve.test:8006" {
		t.Fatal(call)
	}
}

func TestErrors(t *testing.T) {
	cluster := pvetest.New()
	c := client(t, cluster)
	cluster.Set("GET /version", pvetest.Answer{Status: 401})
	_, err := c.Version(ctx)
	var e *Error
	if !errors.As(err, &e) || e.Status != 401 || e.Message != "Anmeldung fehlgeschlagen: Token-ID oder Secret ist falsch." {
		t.Fatal(err)
	}

	cluster.Set("POST /nodes/pve1/lxc", pvetest.Answer{Status: 400, Body: `{"data":null,"errors":{"hostname":"invalid format\n"}}`})
	_, err = c.CreateLXC(ctx, "pve1", Params{"hostname": "x_y", "nameserver": nil, "password": "", "pool": "", "searchdomain": nil, "start": false})
	if !errors.As(err, &e) || e.Status != 400 || e.Errors.Str("hostname") != "invalid format\n" ||
		e.Message != "Proxmox-API POST /nodes/pve1/lxc → 400 Bad Request: hostname: invalid format" {
		t.Fatal(err)
	}
	if body := cluster.Calls("POST ")[0].RawBody; body != "hostname=x_y&start=0" {
		t.Fatal(body)
	}

	cluster.Set("GET /version", pvetest.Answer{Err: errors.New("verweigert")})
	if _, err = c.Version(ctx); !errors.As(err, &e) || e.Status != 0 || e.Message != "Verbindung zu https://pve.test:8006 fehlgeschlagen: verweigert" {
		t.Fatal(err)
	}
}

func TestVMID(t *testing.T) {
	c := client(t, pvetest.New())
	for id, want := range map[int]bool{101: false, 250089: true} {
		if free, err := c.VMIDFree(ctx, id); free != want || err != nil {
			t.Error(id, free, err)
		}
	}
	if id, err := c.NextVMID(ctx); id != 103 || err != nil {
		t.Error(id, err)
	}
}

func TestDestroyAlsoRemovesTheDisks(t *testing.T) {
	cluster := pvetest.New()
	cluster.Set("DELETE /nodes/pve1/lxc/150", "UPID:pve1:destroy")
	if upid, err := client(t, cluster).DestroyLXC(ctx, "pve1", 150); upid != "UPID:pve1:destroy" || err != nil {
		t.Fatal(upid, err)
	}
	if got := cluster.Calls("DELETE ")[0].Query.Encode(); got != "destroy-unreferenced-disks=1&force=1&purge=1" {
		t.Fatal(got)
	}
}

func TestWait(t *testing.T) {
	const upid = "UPID:pve1:0001:0002:0003:vzcreate:150:root@pam!deploy:"
	cluster := pvetest.New()
	asked, starts := 0, []string{}
	cluster.Set("GET /nodes/pve1/tasks/"+upid+"/status", func(pvetest.Request) any {
		if asked++; asked < 2 {
			return pvetest.M{"status": "running"}
		}
		return pvetest.M{"status": "stopped", "exitstatus": "OK"}
	})
	cluster.Set("GET /nodes/pve1/tasks/"+upid+"/log", func(r pvetest.Request) any {
		starts = append(starts, r.Query.Get("start"))
		if r.Query.Get("start") == "0" {
			return []pvetest.M{{"n": 1, "t": "extracting archive"}, {"n": 2, "t": "no content"}}
		}
		return []pvetest.M{{"n": 2, "t": "no content"}, {"n": 3, "t": "TASK OK"}}
	})
	c := client(t, cluster)
	var lines []string
	res, err := c.Wait(ctx, upid, time.Minute, func(l string) { lines = append(lines, l) })
	if err != nil || !res.OK || res.Exit != "OK" {
		t.Fatal(res, err)
	}
	if !slices.Equal(lines, []string{"extracting archive", "TASK OK"}) || !slices.Equal(starts, []string{"0", "2"}) {
		t.Fatal(lines, starts)
	}

	for exit, want := range map[string]bool{"command failed: exit code 1": false, "WARNINGS: 2": true} {
		cluster.Task("POST /x", "UPID:pve1:x", exit)
		cluster.Set("GET /nodes/pve1/tasks/UPID:pve1:x/log", pvetest.Answer{Status: 500})
		if res, err := c.Wait(ctx, "UPID:pve1:x", time.Minute, nil); err != nil || !reflect.DeepEqual(res, Result{want, exit}) {
			t.Error(res, err)
		}
	}

	cluster.Set("GET /nodes/pve1/tasks/UPID:pve1:x/status", pvetest.M{"status": "running"})
	if res, err := c.Wait(ctx, "UPID:pve1:x", 0, nil); err != nil || res.OK || res.Exit != "Zeitüberschreitung" {
		t.Error(res, err)
	}
	// a look at the status fails on the way: the task is followed on
	asked = 0
	cluster.Set("GET /nodes/pve1/tasks/UPID:pve1:y/status", func(pvetest.Request) any {
		switch asked++; asked {
		case 1:
			return pvetest.Answer{Status: 503, Body: `{"data":null}`}
		case 2:
			return pvetest.Answer{Err: errors.New("connection reset by peer")}
		}
		return pvetest.M{"status": "stopped", "exitstatus": "OK"}
	})
	if res, err := c.Wait(ctx, "UPID:pve1:y", time.Minute, nil); err != nil || !res.OK || asked != 3 {
		t.Error(res, err, asked)
	}
	// a refusal stays one, and so does a server that does not come back in time
	cluster.Set("GET /nodes/pve1/tasks/UPID:pve1:y/status", pvetest.Answer{Status: 403, Body: `{"data":null}`})
	if _, err := c.Wait(ctx, "UPID:pve1:y", time.Minute, nil); err == nil || !strings.Contains(err.Error(), "403") {
		t.Error(err)
	}
	cluster.Set("GET /nodes/pve1/tasks/UPID:pve1:y/status", pvetest.Answer{Status: 500, Body: `{"data":null}`})
	if _, err := c.Wait(ctx, "UPID:pve1:y", 0, nil); err == nil || !strings.Contains(err.Error(), "500") {
		t.Error(err)
	}

	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Wait(gone, "UPID:pve1:x", time.Minute, nil); err == nil {
		t.Error("Ende nicht beachtet")
	}
}
