// Package wgt builds and signs the panel app's package (.wgt) without Tizen
// Studio.
//
// A .wgt is a zip of the app's files plus two XML signatures in the W3C
// "XML Digital Signatures for Widgets" form that Tizen uses:
// author-signature.xml (who wrote it) and signature1.xml (the distributor
// certificate, which is the one that names the panels). Each lists a SHA-512
// digest of every file; signature1.xml also covers author-signature.xml.
package wgt

import (
	"archive/zip"
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	AuthorSignatureFile      = "author-signature.xml"
	DistributorSignatureFile = "signature1.xml"

	nsDSig   = "http://www.w3.org/2000/09/xmldsig#"
	algC14N  = "http://www.w3.org/2001/10/xml-exc-c14n#"
	algC14N1 = "http://www.w3.org/2006/12/xml-c14n11"
	algRSA   = "http://www.w3.org/2001/04/xmldsig-more#rsa-sha512"
	algSHA   = "http://www.w3.org/2001/04/xmlenc#sha512"
)

// Signer is a key with its certificate chain, leaf first.
type Signer struct {
	Key   *rsa.PrivateKey
	Chain []*x509.Certificate
}

func (s Signer) check(what string) error {
	if s.Key == nil || len(s.Chain) == 0 {
		return fmt.Errorf("the %s key or certificate is missing", what)
	}
	pub, ok := s.Chain[0].PublicKey.(*rsa.PublicKey)
	if !ok || pub.N.Cmp(s.Key.N) != 0 {
		return fmt.Errorf("the %s certificate does not belong to the %s key", what, what)
	}
	return nil
}

// ReadApp reads the app's files from dir in fsys. Keys use forward slashes.
func ReadApp(fsys fs.FS, dir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		files[strings.TrimPrefix(strings.TrimPrefix(p, dir), "/")] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	if _, ok := files["config.xml"]; !ok {
		return nil, errors.New("the app has no config.xml")
	}
	return files, nil
}

// Info is what config.xml says about the app.
type Info struct {
	Version string // e.g. 0.1.9
	Package string // the 10-character package id, e.g. TessEM32dx
}

// ReadInfo reads the version and package id from config.xml.
func ReadInfo(configXML []byte) (Info, error) {
	var w struct {
		Version string `xml:"version,attr"`
		App     struct {
			Package string `xml:"package,attr"`
		} `xml:"http://tizen.org/ns/widgets application"`
	}
	if err := xml.Unmarshal(configXML, &w); err != nil {
		return Info{}, fmt.Errorf("config.xml: %w", err)
	}
	if w.Version == "" || w.App.Package == "" {
		return Info{}, errors.New("config.xml has no version or no package id")
	}
	if len(w.App.Package) != 10 {
		return Info{}, fmt.Errorf("the package id must be 10 characters for the panel's launcher, got %q", w.App.Package)
	}
	return Info{Version: w.Version, Package: w.App.Package}, nil
}

// CleanServerURL checks a Tesserae address and returns it without a trailing
// slash. An empty address is allowed: it can be entered on the panel.
func CleanServerURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%q is not an address like http://192.168.1.4:8765 or https://tesserae.example", s)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the Tesserae address must not carry a user name, a query or a fragment")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// Configure sets what this build's config.json says: the version from
// config.xml, and the Tesserae address (left out when empty). Other keys the
// app ships with are kept.
func Configure(files map[string][]byte, serverURL string) error {
	info, err := ReadInfo(files["config.xml"])
	if err != nil {
		return err
	}
	cfg := map[string]any{}
	if old, ok := files["config.json"]; ok {
		if err := json.Unmarshal(old, &cfg); err != nil {
			return fmt.Errorf("config.json: %w", err)
		}
	}
	cfg["fwVersion"] = info.Version
	delete(cfg, "serverUrl")
	delete(cfg, "installUrl") // makes the app wait awake for updates; see README
	if serverURL != "" {
		cfg["serverUrl"] = serverURL
	}
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	files["config.json"] = append(out, '\n')
	return nil
}

// SSSPConfig is the file the panel's launcher reads before it downloads the
// package. The size has to be the package's exact size in bytes.
func SSSPConfig(info Info, size int) []byte {
	return []byte(fmt.Sprintf("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<widget>\n  <ver>%s</ver>\n  <size>%d</size>\n  <widgetname>%s</widgetname>\n  <webtype>tizen</webtype>\n</widget>\n",
		info.Version, size, info.Package))
}

// Build signs files and returns the .wgt.
func Build(files map[string][]byte, author, distributor Signer, modTime time.Time) ([]byte, error) {
	if err := author.check("author"); err != nil {
		return nil, err
	}
	if err := distributor.check("distributor"); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		if name == AuthorSignatureFile || isDistributorSignature(name) {
			return nil, fmt.Errorf("the app must not contain %s", name)
		}
		if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || strings.Contains("/"+name+"/", "/../") {
			return nil, fmt.Errorf("bad file name %q", name)
		}
		names = append(names, name)
	}
	sort.Strings(names)

	authorSig, err := sign("AuthorSignature", "author", names, files, author)
	if err != nil {
		return nil, err
	}
	withAuthor := map[string][]byte{AuthorSignatureFile: authorSig}
	for k, v := range files {
		withAuthor[k] = v
	}
	// Every list is in plain byte order, as Tizen Studio writes it. That puts
	// author-signature.xml first, both in signature1.xml and in the zip.
	all := append([]string{AuthorSignatureFile}, names...)
	sort.Strings(all)
	distSig, err := sign("DistributorSignature", "distributor", all, withAuthor, distributor)
	if err != nil {
		return nil, err
	}
	withAuthor[DistributorSignatureFile] = distSig
	all = append(all, DistributorSignatureFile)
	sort.Strings(all)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte) error {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: modTime})
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	for _, name := range all {
		if err := add(name, withAuthor[name]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func isDistributorSignature(name string) bool {
	if !strings.HasPrefix(name, "signature") || !strings.HasSuffix(name, ".xml") {
		return false
	}
	mid := strings.TrimSuffix(strings.TrimPrefix(name, "signature"), ".xml")
	if mid == "" {
		return false
	}
	for _, r := range mid {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func digest(data []byte) string {
	sum := sha512.Sum512(data)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// wrap breaks base64 text every 76 characters, as Tizen Studio's signer does.
func wrap(s string) string {
	var b strings.Builder
	for len(s) > 76 {
		b.WriteString(s[:76])
		b.WriteByte('\n')
		s = s[76:]
	}
	b.WriteString(s)
	return b.String()
}

// refURI writes a file name the way Tizen Studio's signer does: every byte
// outside letters, digits, ".", "-" and "_" is percent-encoded, the "/" of a
// folder included ("js%2Fmain.js").
func refURI(name string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&15])
	}
	return b.String()
}

func xmlAttr(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", "\"", "&quot;", "\t", "&#x9;", "\n", "&#xA;", "\r", "&#xD;").Replace(s)
}

// objectXML is the signature's property block. With withNS it is the block's
// canonical form (Canonical XML 1.1), which is what its digest covers: the
// text is written in canonical form already, so the only difference is the
// namespace the block inherits from the Signature element.
func objectXML(id, role string, withNS bool) string {
	ns := ""
	if withNS {
		ns = ` xmlns="` + nsDSig + `"`
	}
	return `<Object` + ns + ` Id="prop"><SignatureProperties xmlns:dsp="http://www.w3.org/2009/xmldsig-properties">` +
		`<SignatureProperty Id="profile" Target="#` + id + `"><dsp:Profile URI="http://www.w3.org/ns/widgets-digsig#profile"></dsp:Profile></SignatureProperty>` +
		`<SignatureProperty Id="role" Target="#` + id + `"><dsp:Role URI="http://www.w3.org/ns/widgets-digsig#role-` + role + `"></dsp:Role></SignatureProperty>` +
		`<SignatureProperty Id="identifier" Target="#` + id + `"><dsp:Identifier></dsp:Identifier></SignatureProperty>` +
		`</SignatureProperties></Object>`
}

// signedInfoBody is what stands between <SignedInfo> and </SignedInfo>.
func signedInfoBody(id, role string, names []string, files map[string][]byte) string {
	var b strings.Builder
	b.WriteString("\n<CanonicalizationMethod Algorithm=\"" + algC14N + "\"></CanonicalizationMethod>\n")
	b.WriteString("<SignatureMethod Algorithm=\"" + algRSA + "\"></SignatureMethod>\n")
	for _, name := range names {
		b.WriteString("<Reference URI=\"" + xmlAttr(refURI(name)) + "\">\n")
		b.WriteString("<DigestMethod Algorithm=\"" + algSHA + "\"></DigestMethod>\n")
		b.WriteString("<DigestValue>" + wrap(digest(files[name])) + "</DigestValue>\n</Reference>\n")
	}
	b.WriteString("<Reference URI=\"#prop\">\n<Transforms>\n<Transform Algorithm=\"" + algC14N1 + "\"></Transform>\n</Transforms>\n")
	b.WriteString("<DigestMethod Algorithm=\"" + algSHA + "\"></DigestMethod>\n")
	b.WriteString("<DigestValue>" + wrap(digest([]byte(objectXML(id, role, true)))) + "</DigestValue>\n</Reference>\n")
	return b.String()
}

// canonicalSignedInfo is SignedInfo in exclusive canonical form: as written,
// plus the namespace it inherits.
func canonicalSignedInfo(body string) []byte {
	return []byte(`<SignedInfo xmlns="` + nsDSig + `">` + body + `</SignedInfo>`)
}

func sign(id, role string, names []string, files map[string][]byte, s Signer) ([]byte, error) {
	body := signedInfoBody(id, role, names, files)
	sum := sha512.Sum512(canonicalSignedInfo(body))
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.Key, crypto.SHA512, sum[:])
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString(`<Signature xmlns="` + nsDSig + `" Id="` + id + `">` + "\n")
	b.WriteString("<SignedInfo>" + body + "</SignedInfo>\n")
	b.WriteString("<SignatureValue>\n" + wrap(base64.StdEncoding.EncodeToString(sig)) + "\n</SignatureValue>\n")
	b.WriteString("<KeyInfo>\n<X509Data>\n")
	for _, c := range s.Chain {
		b.WriteString("<X509Certificate>\n" + wrap(base64.StdEncoding.EncodeToString(c.Raw)) + "\n</X509Certificate>\n")
	}
	b.WriteString("</X509Data>\n</KeyInfo>\n")
	b.WriteString(objectXML(id, role, false) + "\n</Signature>")
	return []byte(b.String()), nil
}

// A Report says what Check found in a package.
type Report struct {
	Files       int
	Author      *x509.Certificate
	Distributor *x509.Certificate
}

// Check opens a .wgt made by Build and confirms that both signatures verify
// with the certificates inside them and that every file is covered. It does
// not judge the certificates themselves; the panel does that.
func Check(wgt []byte) (*Report, error) {
	zr, err := zip.NewReader(bytes.NewReader(wgt), int64(len(wgt)))
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		files[f.Name] = data
	}
	rep := &Report{}
	for _, sigName := range []string{AuthorSignatureFile, DistributorSignatureFile} {
		doc, ok := files[sigName]
		if !ok {
			return nil, fmt.Errorf("%s is missing", sigName)
		}
		cert, covered, err := checkSignature(doc, files)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", sigName, err)
		}
		for name := range files {
			if name == sigName || isDistributorSignature(name) || (sigName == AuthorSignatureFile && name == AuthorSignatureFile) {
				continue
			}
			if !covered[name] {
				return nil, fmt.Errorf("%s does not cover %s", sigName, name)
			}
		}
		if sigName == AuthorSignatureFile {
			rep.Author = cert
		} else {
			rep.Distributor = cert
		}
	}
	rep.Files = len(files) - 2
	return rep, nil
}

type sigDoc struct {
	SignedInfo struct {
		References []struct {
			URI         string `xml:"URI,attr"`
			DigestValue string `xml:"DigestValue"`
		} `xml:"Reference"`
	} `xml:"SignedInfo"`
	SignatureValue string   `xml:"SignatureValue"`
	Certificates   []string `xml:"KeyInfo>X509Data>X509Certificate"`
	Object         struct {
		Properties []struct {
			ID   string `xml:"Id,attr"`
			Role struct {
				URI string `xml:"URI,attr"`
			} `xml:"http://www.w3.org/2009/xmldsig-properties Role"`
		} `xml:"SignatureProperties>SignatureProperty"`
	} `xml:"Object"`
	ID string `xml:"Id,attr"`
}

func unwrap(s string) string { return strings.Join(strings.Fields(s), "") }

func unb64(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(unwrap(s)) }

func checkSignature(doc []byte, files map[string][]byte) (*x509.Certificate, map[string]bool, error) {
	var d sigDoc
	if err := xml.Unmarshal(doc, &d); err != nil {
		return nil, nil, err
	}
	if len(d.Certificates) == 0 {
		return nil, nil, errors.New("no certificate inside")
	}
	der, err := unb64(d.Certificates[0])
	if err != nil {
		return nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, err
	}
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, nil, errors.New("the certificate's key is not RSA")
	}
	text := string(doc)
	start, end := strings.Index(text, "<SignedInfo>"), strings.Index(text, "</SignedInfo>")
	if start < 0 || end < start {
		return nil, nil, errors.New("no SignedInfo")
	}
	sum := sha512.Sum512(canonicalSignedInfo(text[start+len("<SignedInfo>") : end]))
	sig, err := unb64(d.SignatureValue)
	if err != nil {
		return nil, nil, err
	}
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA512, sum[:], sig); err != nil {
		return nil, nil, errors.New("the signature does not match its certificate")
	}
	role := ""
	for _, p := range d.Object.Properties {
		if p.ID == "role" {
			role = strings.TrimPrefix(p.Role.URI, "http://www.w3.org/ns/widgets-digsig#role-")
		}
	}
	covered := map[string]bool{}
	for _, r := range d.SignedInfo.References {
		if r.URI == "#prop" {
			if unwrap(r.DigestValue) != digest([]byte(objectXML(d.ID, role, true))) {
				return nil, nil, errors.New("the property block's digest is wrong")
			}
			continue
		}
		name, err := url.PathUnescape(r.URI)
		if err != nil {
			return nil, nil, err
		}
		data, ok := files[name]
		if !ok {
			return nil, nil, fmt.Errorf("%s is listed but not in the package", name)
		}
		if unwrap(r.DigestValue) != digest(data) {
			return nil, nil, fmt.Errorf("the digest of %s is wrong", name)
		}
		covered[name] = true
	}
	return cert, covered, nil
}
