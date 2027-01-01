// Package pki does the local cryptography of the setup program: RSA keys,
// the two certificate requests Samsung's service expects, and reading the
// certificates it returns.
//
// The formats follow Samsung's Certificate Extension 2.0.75 as documented in
// github.com/gifflet/tizen-cert-cli (docs/SAMSUNG-CERT-API-SPEC.md): RSA 2048,
// SHA512withRSA, and a distributor request whose subject alternative names
// are URIs of the form "URN:tizen:deviceid=<DUID>".
package pki

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	deviceIDPrefix = "URN:tizen:deviceid="
	packageIDName  = "URN:tizen:packageid="

	// MaxDUIDs is the most device IDs Samsung's own tool accepts for one
	// distributor certificate.
	MaxDUIDs = 50
)

var (
	oidSubjectAltName = asn1.ObjectIdentifier{2, 5, 29, 17}
	oidEmailAddress   = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 1}

	duidPattern = regexp.MustCompile(`^[A-Za-z0-9]{10,64}$`)
)

// ValidDUID reports whether s looks like a device ID as `sdb shell 0 getduid`
// prints it: one bare token of letters and digits.
func ValidDUID(s string) bool { return duidPattern.MatchString(s) }

// CleanDUIDs trims, drops empties and duplicates, and checks every ID.
func CleanDUIDs(in []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, d := range in {
		d = strings.TrimSpace(d)
		if d == "" || seen[d] {
			continue
		}
		if !ValidDUID(d) {
			return nil, fmt.Errorf("%q is not a panel ID: expected 10 to 64 letters and digits, as `sdb shell 0 getduid` prints it", d)
		}
		seen[d] = true
		out = append(out, d)
	}
	if len(out) == 0 {
		return nil, errors.New("no panel ID given")
	}
	if len(out) > MaxDUIDs {
		return nil, fmt.Errorf("Samsung accepts at most %d panel IDs in one certificate, got %d", MaxDUIDs, len(out))
	}
	return out, nil
}

// NewKey makes the RSA 2048 key Samsung's service expects.
func NewKey() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) }

// AuthorCSR is the request for the author certificate. Only the name is
// needed; Samsung's wizard also asks for an organisation and a place, and
// accepts them empty.
func AuthorCSR(key *rsa.PrivateKey, name string) ([]byte, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("the author certificate needs a name")
	}
	return csr(&x509.CertificateRequest{
		Subject:            pkix.Name{CommonName: name},
		SignatureAlgorithm: x509.SHA512WithRSA,
	}, key)
}

// DistributorCSR is the request for the distributor certificate: subject
// CN=TizenSDK with the account's e-mail address, and one URI per panel.
func DistributorCSR(key *rsa.PrivateKey, email string, duids []string) ([]byte, error) {
	duids, err := CleanDUIDs(duids)
	if err != nil {
		return nil, err
	}
	san, err := deviceSAN(duids)
	if err != nil {
		return nil, err
	}
	subject := pkix.Name{CommonName: "TizenSDK"}
	if email != "" {
		subject.ExtraNames = []pkix.AttributeTypeAndValue{
			{Type: oidEmailAddress, Value: asn1.RawValue{Tag: asn1.TagIA5String, Bytes: []byte(email)}},
		}
	}
	return csr(&x509.CertificateRequest{
		Subject:            subject,
		SignatureAlgorithm: x509.SHA512WithRSA,
		ExtraExtensions:    []pkix.Extension{{Id: oidSubjectAltName, Value: san}},
	}, key)
}

// deviceSAN encodes GeneralNames by hand. Go's url.URL would write the
// "URN:" scheme in lower case, and the string has to arrive as Samsung's own
// tool writes it.
func deviceSAN(duids []string) ([]byte, error) {
	names := []asn1.RawValue{{Class: asn1.ClassContextSpecific, Tag: 6, Bytes: []byte(packageIDName)}}
	for _, d := range duids {
		names = append(names, asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 6, Bytes: []byte(deviceIDPrefix + d)})
	}
	return asn1.Marshal(names)
}

func csr(tpl *x509.CertificateRequest, key *rsa.PrivateKey) ([]byte, error) {
	der, err := x509.CreateCertificateRequest(rand.Reader, tpl, key)
	if err != nil {
		return nil, fmt.Errorf("making the certificate request: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), nil
}

// KeyPEM writes a key as an unencrypted PKCS#8 PEM block. The caller keeps
// the file readable by its owner only.
func KeyPEM(key *rsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// ParseKeyPEM reads a key written by KeyPEM (or a PKCS#1 "RSA PRIVATE KEY").
func ParseKeyPEM(data []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("no PEM block in the key file")
	}
	if block.Type == "RSA PRIVATE KEY" {
		return x509.ParsePKCS1PrivateKey(block.Bytes)
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the key is not an RSA key")
	}
	return key, nil
}

// ParseCertsPEM reads every certificate in data.
func ParseCertsPEM(data []byte) ([]*x509.Certificate, error) {
	var out []*x509.Certificate
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("reading a certificate: %w", err)
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, errors.New("no certificate found")
	}
	return out, nil
}

// SubjectEmail gives the emailAddress attribute of a parsed name, or "".
// (Name.String prints that attribute in a form that differs between Go
// versions, so nothing should read it from there.)
func SubjectEmail(n pkix.Name) string {
	for _, a := range n.Names {
		if a.Type.Equal(oidEmailAddress) {
			if v, ok := a.Value.(string); ok {
				return v
			}
		}
	}
	return ""
}

// DeviceIDs lists the panel IDs a distributor certificate names, read from
// the raw extension so that their spelling is kept.
func DeviceIDs(cert *x509.Certificate) []string {
	var out []string
	for _, ext := range cert.Extensions {
		if !ext.Id.Equal(oidSubjectAltName) {
			continue
		}
		var names []asn1.RawValue
		if _, err := asn1.Unmarshal(ext.Value, &names); err != nil {
			continue
		}
		for _, n := range names {
			if n.Class != asn1.ClassContextSpecific || n.Tag != 6 {
				continue
			}
			s := string(n.Bytes)
			if len(s) > len(deviceIDPrefix) && strings.EqualFold(s[:len(deviceIDPrefix)], deviceIDPrefix) {
				out = append(out, s[len(deviceIDPrefix):])
			}
		}
	}
	return out
}

// MatchesKey reports whether cert was issued for key.
func MatchesKey(cert *x509.Certificate, key *rsa.PrivateKey) bool {
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	return ok && pub.N.Cmp(key.N) == 0 && pub.E == key.E
}
