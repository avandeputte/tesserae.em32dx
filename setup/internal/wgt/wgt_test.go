package wgt

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type testCA struct {
	key  *rsa.PrivateKey
	cert *x509.Certificate
}

var serial int64

func issue(t *testing.T, cn string, isCA bool, parent *testCA) *testCA {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	serial++
	tpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  isCA,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature,
	}
	if isCA {
		tpl.KeyUsage |= x509.KeyUsageCertSign
	}
	signer, signerKey := tpl, key
	if parent != nil {
		signer, signerKey = parent.cert, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, signer, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{key, cert}
}

type fixture struct {
	root        *testCA
	author      Signer
	distributor Signer
}

func newFixture(t *testing.T) fixture {
	root := issue(t, "Test Root", true, nil)
	ca := issue(t, "Test CA", true, root)
	a := issue(t, "Test Author", false, ca)
	d := issue(t, "TizenSDK", false, ca)
	return fixture{
		root:        root,
		author:      Signer{Key: a.key, Chain: []*x509.Certificate{a.cert, ca.cert}},
		distributor: Signer{Key: d.key, Chain: []*x509.Certificate{d.cert, ca.cert}},
	}
}

func sampleFiles() map[string][]byte {
	return map[string][]byte{
		"config.xml":    []byte(`<?xml version="1.0"?><widget xmlns="http://www.w3.org/ns/widgets" xmlns:tizen="http://tizen.org/ns/widgets" version="1.2.3"><tizen:application id="TessEM32dx.Tesserae" package="TessEM32dx" required_version="8.0"/></widget>`),
		"config.json":   []byte(`{ "fwVersion": "0.0.1", "serverUrl": "http://old.example:1", "installUrl": "http://x/install", "sleepMinS": 60 }`),
		"index.html":    []byte("<!doctype html><title>x</title>"),
		"js/main.js":    []byte("console.log('hi')\n"),
		"img/a b&c.png": {0, 1, 2, 3, 255},
		"css/empty.css": {},
		"js/deep/é.js":  []byte("// utf-8 name\n"),
	}
}

func unzipTo(t *testing.T, wgt []byte, dir string) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(wgt), int64(len(wgt)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		p := filepath.Join(dir, filepath.FromSlash(f.Name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		rc, _ := f.Open()
		data, _ := io.ReadAll(rc)
		rc.Close()
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBuildAndCheck(t *testing.T) {
	fx := newFixture(t)
	files := sampleFiles()
	pkg, err := Build(files, fx.author, fx.distributor, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	rep, err := Check(pkg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Files != len(files) {
		t.Fatalf("files: got %d, want %d", rep.Files, len(files))
	}
	if rep.Author.Subject.CommonName != "Test Author" || rep.Distributor.Subject.CommonName != "TizenSDK" {
		t.Fatalf("wrong certificates: %s / %s", rep.Author.Subject.CommonName, rep.Distributor.Subject.CommonName)
	}
}

// The panel verifies with libxmlsec. xmlsec1 is the same library's command
// line tool, so it is the closest check there is short of a panel.
func TestSignaturesVerifyWithXmlsec(t *testing.T) {
	xmlsec, err := exec.LookPath("xmlsec1")
	if err != nil {
		t.Skip("xmlsec1 is not installed")
	}
	fx := newFixture(t)
	pkg, err := Build(sampleFiles(), fx.author, fx.distributor, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	unzipTo(t, pkg, dir)
	rootPEM := filepath.Join(t.TempDir(), "root.pem")
	if err := os.WriteFile(rootPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: fx.root.cert.Raw}), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{AuthorSignatureFile, DistributorSignatureFile} {
		cmd := exec.Command(xmlsec, "--verify", "--trusted-pem", rootPEM, name)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "OK") {
			t.Fatalf("%s did not verify: %v\n%s", name, err, out)
		}
	}
	// and it must notice a changed file
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(xmlsec, "--verify", "--trusted-pem", rootPEM, AuthorSignatureFile)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("a changed file still verified:\n%s", out)
	}
}

func rezip(t *testing.T, wgt []byte, change func(name string, data []byte) []byte) []byte {
	t.Helper()
	zr, _ := zip.NewReader(bytes.NewReader(wgt), int64(len(wgt)))
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range zr.File {
		rc, _ := f.Open()
		data, _ := io.ReadAll(rc)
		rc.Close()
		data = change(f.Name, data)
		if data == nil {
			continue
		}
		w, _ := zw.Create(f.Name)
		w.Write(data)
	}
	if extra := change("", nil); extra != nil {
		w, _ := zw.Create("extra.js")
		w.Write(extra)
	}
	zw.Close()
	return buf.Bytes()
}

func TestCheckCatchesTampering(t *testing.T) {
	fx := newFixture(t)
	pkg, err := Build(sampleFiles(), fx.author, fx.distributor, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(string, []byte) []byte{
		"changed file": func(n string, d []byte) []byte {
			if n == "js/main.js" {
				return []byte("evil()")
			}
			return d
		},
		"added file": func(n string, d []byte) []byte {
			if n == "" {
				return []byte("extra")
			}
			return d
		},
		"changed digest": func(n string, d []byte) []byte {
			if n == DistributorSignatureFile {
				return bytes.Replace(d, []byte("<DigestValue>"), []byte("<DigestValue>A"), 1)
			}
			return d
		},
		"changed author signature": func(n string, d []byte) []byte {
			if n == AuthorSignatureFile {
				return bytes.Replace(d, []byte("role-author"), []byte("role-distributor"), 1)
			}
			return d
		},
	}
	for name, change := range cases {
		if _, err := Check(rezip(t, pkg, change)); err == nil {
			t.Errorf("%s: not noticed", name)
		}
	}
	same := rezip(t, pkg, func(n string, d []byte) []byte { return d })
	if _, err := Check(same); err != nil {
		t.Errorf("an unchanged package failed: %v", err)
	}
}

func TestBuildRefusesWrongKeyAndSignatureNames(t *testing.T) {
	fx := newFixture(t)
	other := newFixture(t)
	bad := Signer{Key: other.author.Key, Chain: fx.author.Chain}
	if _, err := Build(sampleFiles(), bad, fx.distributor, time.Now()); err == nil {
		t.Error("a key that does not match its certificate was accepted")
	}
	for _, name := range []string{"author-signature.xml", "signature1.xml", "signature22.xml", "../x", "a/../b"} {
		files := sampleFiles()
		files[name] = []byte("x")
		if _, err := Build(files, fx.author, fx.distributor, time.Now()); err == nil {
			t.Errorf("%s was accepted inside the app", name)
		}
	}
	files := sampleFiles()
	files["signature.xml"], files["signatures.xml"] = []byte("x"), []byte("x")
	if _, err := Build(files, fx.author, fx.distributor, time.Now()); err != nil {
		t.Errorf("ordinary file names were refused: %v", err)
	}
}

func TestConfigure(t *testing.T) {
	files := sampleFiles()
	if err := Configure(files, "https://dash.example"); err != nil {
		t.Fatal(err)
	}
	got := string(files["config.json"])
	for _, want := range []string{`"fwVersion": "1.2.3"`, `"serverUrl": "https://dash.example"`, `"sleepMinS": 60`} {
		if !strings.Contains(got, want) {
			t.Errorf("config.json lacks %s:\n%s", want, got)
		}
	}
	if strings.Contains(got, "installUrl") || strings.Contains(got, "old.example") {
		t.Errorf("config.json kept what it should drop:\n%s", got)
	}
	if err := Configure(files, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(files["config.json"]), "serverUrl") {
		t.Error("an empty address left a serverUrl behind")
	}
}

func TestCleanServerURL(t *testing.T) {
	good := map[string]string{
		"":                            "",
		" http://192.168.1.4:8765/ ":  "http://192.168.1.4:8765",
		"https://dash.example":        "https://dash.example",
		"https://host.example/tess//": "https://host.example/tess",
	}
	for in, want := range good {
		got, err := CleanServerURL(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"dash.example", "ftp://x", "http://", "http://u:p@host", "http://host/?a=1", "http://host/#x"} {
		if _, err := CleanServerURL(in); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}

func TestInfoAndSSSP(t *testing.T) {
	info, err := ReadInfo(sampleFiles()["config.xml"])
	if err != nil || info.Version != "1.2.3" || info.Package != "TessEM32dx" {
		t.Fatalf("got %+v, %v", info, err)
	}
	want := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<widget>\n  <ver>1.2.3</ver>\n  <size>4321</size>\n  <widgetname>TessEM32dx</widgetname>\n  <webtype>tizen</webtype>\n</widget>\n"
	if got := string(SSSPConfig(info, 4321)); got != want {
		t.Errorf("sssp_config.xml:\n%s", got)
	}
	if _, err := ReadInfo([]byte(`<widget xmlns:tizen="http://tizen.org/ns/widgets" version="1"><tizen:application package="short"/></widget>`)); err == nil {
		t.Error("a package id that is not 10 characters was accepted")
	}
}

// Tizen Studio writes the same property block into every package, so its
// digest is a constant. These two are the values found in packages signed by
// Tizen Studio (reisxd/tizen.js carries the same two). Matching them shows
// that the block and its canonical form are byte for byte what the panel
// expects.
func TestPropertyBlockDigestsMatchTizenStudio(t *testing.T) {
	if got, want := digest([]byte(objectXML("AuthorSignature", "author", true))), "aXbSAVgmAz0GsBUeZ1UmNDRrxkWhDUVGb45dZcNRq429wX3X+x6kaXT3NdNDTSNVTU+ypkysPMGvQY10fG1EWQ=="; got != want {
		t.Errorf("author block: %s", got)
	}
	if got, want := digest([]byte(objectXML("DistributorSignature", "distributor", true))), "/r5npk2VVA46QFJnejgONBEh4BWtjrtu9x/IFeLksjWyGmB/cMWKSJWQl7aU3YRQRZ3AesG8gF7qGyvKX9Snig=="; got != want {
		t.Errorf("distributor block: %s", got)
	}
}

// The layout below is that of a package Tizen Studio signed for a real
// EM32DX (2027-01-01), with every base64 payload replaced by its length.
func TestLayoutMatchesTizenStudio(t *testing.T) {
	fx := newFixture(t)
	files := map[string][]byte{"config.xml": []byte("<widget/>"), "js/platform/tizen.js": []byte("x"), "icon.png": {1}}
	pkg, err := Build(files, fx.author, fx.distributor, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	zr, _ := zip.NewReader(bytes.NewReader(pkg), int64(len(pkg)))
	var order []string
	got := map[string]string{}
	for _, f := range zr.File {
		order = append(order, f.Name)
		if f.Method != zip.Deflate {
			t.Errorf("%s is not deflated", f.Name)
		}
		rc, _ := f.Open()
		data, _ := io.ReadAll(rc)
		rc.Close()
		got[f.Name] = string(data)
	}
	if want := "author-signature.xml config.xml icon.png js/platform/tizen.js signature1.xml"; strings.Join(order, " ") != want {
		t.Errorf("zip order: %v", order)
	}

	shape := func(doc string) string {
		var out []string
		payload := 0
		flush := func() {
			if payload > 0 {
				out = append(out, "["+strconv.Itoa(payload)+"]")
				payload = 0
			}
		}
		for _, line := range strings.Split(doc, "\n") {
			if i := strings.Index(line, "<DigestValue>"); i == 0 {
				out = append(out, "<DigestValue>["+strconv.Itoa(len(line)-len("<DigestValue>"))+"+")
				continue
			}
			if strings.HasSuffix(line, "</DigestValue>") {
				out[len(out)-1] += strconv.Itoa(len(line)-len("</DigestValue>")) + "]</DigestValue>"
				continue
			}
			if line != "" && !strings.ContainsAny(line, "<>") {
				if len(line) > 76 {
					t.Errorf("a base64 line is %d long", len(line))
				}
				payload += len(line)
				continue
			}
			flush()
			out = append(out, line)
		}
		flush()
		return strings.Join(out, "\n")
	}
	ref := func(uri string) string {
		return `<Reference URI="` + uri + `">` + "\n" + `<DigestMethod Algorithm="http://www.w3.org/2001/04/xmlenc#sha512"></DigestMethod>` + "\n<DigestValue>[76+12]</DigestValue>\n</Reference>\n"
	}
	want := func(id, role string, uris []string, certLens [2]int) string {
		s := `<Signature xmlns="http://www.w3.org/2000/09/xmldsig#" Id="` + id + `">` + "\n<SignedInfo>\n" +
			`<CanonicalizationMethod Algorithm="http://www.w3.org/2001/10/xml-exc-c14n#"></CanonicalizationMethod>` + "\n" +
			`<SignatureMethod Algorithm="http://www.w3.org/2001/04/xmldsig-more#rsa-sha512"></SignatureMethod>` + "\n"
		for _, u := range uris {
			s += ref(u)
		}
		s += `<Reference URI="#prop">` + "\n<Transforms>\n" + `<Transform Algorithm="http://www.w3.org/2006/12/xml-c14n11"></Transform>` + "\n</Transforms>\n" +
			`<DigestMethod Algorithm="http://www.w3.org/2001/04/xmlenc#sha512"></DigestMethod>` + "\n<DigestValue>[76+12]</DigestValue>\n</Reference>\n</SignedInfo>\n" +
			"<SignatureValue>\n[344]\n</SignatureValue>\n<KeyInfo>\n<X509Data>\n" +
			"<X509Certificate>\n[" + strconv.Itoa(certLens[0]) + "]\n</X509Certificate>\n<X509Certificate>\n[" + strconv.Itoa(certLens[1]) + "]\n</X509Certificate>\n" +
			"</X509Data>\n</KeyInfo>\n" +
			`<Object Id="prop"><SignatureProperties xmlns:dsp="http://www.w3.org/2009/xmldsig-properties"><SignatureProperty Id="profile" Target="#` + id + `"><dsp:Profile URI="http://www.w3.org/ns/widgets-digsig#profile"></dsp:Profile></SignatureProperty><SignatureProperty Id="role" Target="#` + id + `"><dsp:Role URI="http://www.w3.org/ns/widgets-digsig#role-` + role + `"></dsp:Role></SignatureProperty><SignatureProperty Id="identifier" Target="#` + id + `"><dsp:Identifier></dsp:Identifier></SignatureProperty></SignatureProperties></Object>` +
			"\n</Signature>"
		return s
	}
	b64 := func(c *x509.Certificate) int { return (len(c.Raw) + 2) / 3 * 4 }
	cases := []struct {
		file, id, role string
		uris           []string
		signer         Signer
	}{
		{AuthorSignatureFile, "AuthorSignature", "author", []string{"config.xml", "icon.png", "js%2Fplatform%2Ftizen.js"}, fx.author},
		{DistributorSignatureFile, "DistributorSignature", "distributor", []string{"author-signature.xml", "config.xml", "icon.png", "js%2Fplatform%2Ftizen.js"}, fx.distributor},
	}
	for _, c := range cases {
		doc := got[c.file]
		if strings.Contains(doc, "\r") || strings.HasSuffix(doc, "\n") || strings.HasPrefix(doc, "<?xml") {
			t.Errorf("%s: wrong line ends or an XML declaration", c.file)
		}
		w := want(c.id, c.role, c.uris, [2]int{b64(c.signer.Chain[0]), b64(c.signer.Chain[1])})
		if g := shape(doc); g != w {
			t.Errorf("%s has another layout than Tizen Studio's:\n--- got\n%s\n--- want\n%s", c.file, g, w)
		}
	}
}
