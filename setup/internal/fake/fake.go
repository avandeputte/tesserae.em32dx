// Package fake stands in for Samsung in tests and in the development
// server: a certificate service that issues real (but worthless)
// certificates from the requests it is sent, and a sign-in that completes
// without a browser.
package fake

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"math/big"
	"sync"
	"time"

	"github.com/avandeputte/tesserae.em32dx/setup/internal/samsung"
)

// A CA is a throwaway certificate authority.
type CA struct {
	Key  *rsa.PrivateKey
	Cert *x509.Certificate
}

var (
	mu     sync.Mutex
	serial int64 = 100
)

func next() *big.Int {
	mu.Lock()
	defer mu.Unlock()
	serial++
	return big.NewInt(serial)
}

func NewCA(cn string) *CA {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	tpl := &x509.Certificate{SerialNumber: next(), Subject: pkix.Name{CommonName: cn}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(10 * 365 * 24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return &CA{key, cert}
}

// Samsung is the stand-in certificate service.
type Samsung struct {
	Author, Partner *CA
	Refuse          error         // when set, every request is refused with it
	Delay           time.Duration // how long a request takes

	AuthorCalls     int
	DistributorReqs []*x509.CertificateRequest
	Privileges      []string
	Sessions        []samsung.Session
}

func NewSamsung() *Samsung {
	return &Samsung{Author: NewCA("Fake Author CA"), Partner: NewCA("Fake Partner CA")}
}

func (f *Samsung) issue(csrPEM []byte, by *CA) ([]byte, *x509.CertificateRequest, error) {
	time.Sleep(f.Delay)
	block, _ := pem.Decode(csrPEM)
	if block == nil {
		return nil, nil, errors.New("not a certificate request")
	}
	req, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return nil, nil, err
	}
	if err := req.CheckSignature(); err != nil {
		return nil, nil, err
	}
	tpl := &x509.Certificate{SerialNumber: next(), RawSubject: req.RawSubject, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(365 * 24 * time.Hour)}
	for _, ext := range req.Extensions {
		if ext.Id.Equal(asn1.ObjectIdentifier{2, 5, 29, 17}) {
			tpl.ExtraExtensions = append(tpl.ExtraExtensions, ext)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, by.Cert, req.PublicKey, by.Key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), req, nil
}

func (f *Samsung) IssueAuthor(s samsung.Session, csrPEM []byte) ([]byte, error) {
	f.Sessions = append(f.Sessions, s)
	if f.Refuse != nil {
		return nil, f.Refuse
	}
	f.AuthorCalls++
	out, _, err := f.issue(csrPEM, f.Author)
	return out, err
}

func (f *Samsung) IssueDistributor(s samsung.Session, csrPEM []byte, privilege string) ([]byte, error) {
	f.Sessions = append(f.Sessions, s)
	f.Privileges = append(f.Privileges, privilege)
	if f.Refuse != nil {
		return nil, f.Refuse
	}
	out, req, err := f.issue(csrPEM, f.Partner)
	f.DistributorReqs = append(f.DistributorReqs, req)
	return out, err
}

// SignIn is a sign-in that ends when Finish or Cancel is called.
type SignIn struct {
	once sync.Once
	done chan struct{}
	sess samsung.Session
	err  error
}

func NewSignIn() *SignIn { return &SignIn{done: make(chan struct{})} }

func (f *SignIn) Done() <-chan struct{}            { return f.done }
func (f *SignIn) Result() (samsung.Session, error) { return f.sess, f.err }
func (f *SignIn) Cancel()                          { f.Finish(samsung.Session{}, errors.New("cancelled")) }
func (f *SignIn) Finish(s samsung.Session, err error) {
	f.once.Do(func() {
		f.sess, f.err = s, err
		close(f.done)
	})
}
