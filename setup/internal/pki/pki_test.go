package pki

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
)

func parseCSR(t *testing.T, data []byte) *x509.CertificateRequest {
	t.Helper()
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		t.Fatalf("not a certificate request: %q", data)
	}
	req, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := req.CheckSignature(); err != nil {
		t.Fatal(err)
	}
	return req
}

func TestAuthorCSR(t *testing.T) {
	key, _ := NewKey()
	if key.N.BitLen() != 2048 {
		t.Fatalf("key is %d bits", key.N.BitLen())
	}
	data, err := AuthorCSR(key, " Dana ")
	if err != nil {
		t.Fatal(err)
	}
	req := parseCSR(t, data)
	if req.Subject.CommonName != "Dana" || req.SignatureAlgorithm != x509.SHA512WithRSA {
		t.Fatalf("got %q, %v", req.Subject.CommonName, req.SignatureAlgorithm)
	}
	if _, err := AuthorCSR(key, "  "); err == nil {
		t.Error("an empty name was accepted")
	}
}

func TestDistributorCSR(t *testing.T) {
	key, _ := NewKey()
	data, err := DistributorCSR(key, "dana@example.com", []string{"ABCDEFGHJK123", " ZYXWVUTSRQ987 ", "ABCDEFGHJK123"})
	if err != nil {
		t.Fatal(err)
	}
	req := parseCSR(t, data)
	if req.Subject.CommonName != "TizenSDK" || req.SignatureAlgorithm != x509.SHA512WithRSA {
		t.Fatalf("got %q, %v", req.Subject.CommonName, req.SignatureAlgorithm)
	}
	if got := SubjectEmail(req.Subject); got != "dana@example.com" {
		t.Errorf("e-mail in the subject: %q (%s)", got, req.Subject)
	}
	// Samsung's tool sends the address as an IA5String.
	if !bytes.Contains(req.RawSubject, append([]byte{0x16, 16}, "dana@example.com"...)) {
		t.Error("the e-mail address is not an IA5String")
	}
	// The names must arrive spelled as Samsung's tool spells them, in this order.
	want := []string{"URN:tizen:packageid=", "URN:tizen:deviceid=ABCDEFGHJK123", "URN:tizen:deviceid=ZYXWVUTSRQ987"}
	pos := 0
	for _, w := range want {
		i := bytes.Index(req.Raw[pos:], append([]byte{0x86, byte(len(w))}, w...))
		if i < 0 {
			t.Fatalf("the request lacks the URI name %q (or the order is wrong)", w)
		}
		pos += i + 1
	}
	if n := bytes.Count(req.Raw, []byte("URN:tizen:deviceid=")); n != 2 {
		t.Errorf("%d device names, want 2 (a repeated ID is listed once)", n)
	}
}

func TestCleanDUIDs(t *testing.T) {
	if _, err := CleanDUIDs([]string{"", " "}); err == nil {
		t.Error("no ID was accepted")
	}
	for _, bad := range []string{"short", "has space 12345", "2.0#ABCDEFGHJK", "abc-def-ghi-jkl", strings.Repeat("A", 65)} {
		if _, err := CleanDUIDs([]string{bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	many := make([]string, 51)
	for i := range many {
		many[i] = "ABCDEFGHJK" + string(rune('A'+i/26)) + string(rune('A'+i%26))
	}
	if _, err := CleanDUIDs(many); err == nil {
		t.Error("51 IDs were accepted")
	}
	if got, err := CleanDUIDs(many[:50]); err != nil || len(got) != 50 {
		t.Errorf("50 IDs: %d, %v", len(got), err)
	}
}

func TestKeyRoundTrip(t *testing.T) {
	key, _ := NewKey()
	data, err := KeyPEM(key)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseKeyPEM(data)
	if err != nil || back.N.Cmp(key.N) != 0 {
		t.Fatalf("round trip failed: %v", err)
	}
	if _, err := ParseKeyPEM([]byte("nothing")); err == nil {
		t.Error("junk was accepted as a key")
	}
}
