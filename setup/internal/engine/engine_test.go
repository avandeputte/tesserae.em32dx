package engine

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	em32dx "github.com/avandeputte/tesserae.em32dx"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/fake"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/pki"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/samsung"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/wgt"
)

type rig struct {
	*Engine
	samsung *fake.Samsung
	signIn  *fake.SignIn
}

const (
	duidA = "ABCDEFGHJK123"
	duidB = "ZYXWVUTSRQ987"
	token = "SECRET-ACCESS-TOKEN"
)

func newRig(t *testing.T) *rig {
	t.Helper()
	e, err := New(filepath.Join(t.TempDir(), "data"), em32dx.AppFS, "app")
	if err != nil {
		t.Fatal(err)
	}
	fs := fake.NewSamsung()
	r := &rig{Engine: e, samsung: fs}
	e.Issuer, e.AuthorCA, e.DistributorCA, e.SDB = fs, fs.Author.Cert, fs.Partner.Cert, ""
	e.StartSignIn = func(time.Duration) (PendingSignIn, error) {
		r.signIn = fake.NewSignIn()
		return r.signIn, nil
	}
	return r
}

func (r *rig) signedIn(t *testing.T) {
	t.Helper()
	if _, err := r.BeginSignIn(); err != nil {
		t.Fatal(err)
	}
	r.signIn.Finish(samsung.Session{AccessToken: token, UserID: "uid-1", Email: "dana@example.com"}, nil)
	for i := 0; i < 200 && r.State().SignIn.State != "done"; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if st := r.State().SignIn; st.State != "done" || st.Email != "d***@example.com" {
		t.Fatalf("sign-in state: %+v", st)
	}
}

func (r *rig) settings(t *testing.T, url string, duids ...string) {
	t.Helper()
	if _, err := r.SaveSettings(Settings{ServerURL: url, DUIDs: duids}); err != nil {
		t.Fatal(err)
	}
}

func unzip(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		out[f.Name], _ = io.ReadAll(rc)
		rc.Close()
	}
	return out
}

func TestSettingsAreChecked(t *testing.T) {
	r := newRig(t)
	bad := []Settings{
		{ServerURL: "dash.example", DUIDs: []string{duidA}},
		{ServerURL: "http://ok.example", DUIDs: nil},
		{ServerURL: "http://ok.example", DUIDs: []string{"not an id"}},
		{ServerURL: "http://ok.example", DUIDs: []string{duidA}, InstallPort: 80},
	}
	for _, s := range bad {
		if _, err := r.SaveSettings(s); err == nil {
			t.Errorf("%+v was accepted", s)
		}
	}
	got, err := r.SaveSettings(Settings{ServerURL: " https://dash.example/ ", DUIDs: []string{duidA, "", duidA, " " + duidB}})
	if err != nil || got.ServerURL != "https://dash.example" || len(got.DUIDs) != 2 || got.InstallPort != DefaultInstallPort {
		t.Fatalf("got %+v, %v", got, err)
	}
	if again := r.Settings(); again.ServerURL != got.ServerURL || len(again.DUIDs) != 2 {
		t.Fatalf("not kept: %+v", again)
	}
}

func TestFromNothingToAPackage(t *testing.T) {
	r := newRig(t)
	r.settings(t, "https://dash.example", duidA, duidB)
	if err := r.Certificates(); err == nil {
		t.Fatal("certificates were asked for without a sign-in")
	}
	if err := r.Build(); err == nil {
		t.Fatal("a package was built without certificates")
	}
	r.signedIn(t)
	if err := r.Certificates(); err != nil {
		t.Fatal(err)
	}
	// what was sent to Samsung
	if len(r.samsung.Privileges) != 1 || r.samsung.Privileges[0] != "Partner" {
		t.Errorf("privilege levels asked for: %v", r.samsung.Privileges)
	}
	for _, s := range r.samsung.Sessions {
		if s.AccessToken != token || s.UserID != "uid-1" {
			t.Errorf("session sent: %+v", s)
		}
	}
	req := r.samsung.DistributorReqs[0]
	if pki.SubjectEmail(req.Subject) != "dana@example.com" || req.Subject.CommonName != "TizenSDK" {
		t.Errorf("distributor subject: %s", req.Subject)
	}

	st := r.State()
	if !st.Author.Present || st.Author.Name != "Tesserae EM32DX" {
		t.Errorf("author: %+v", st.Author)
	}
	d := st.Distributor
	if !d.Present || !d.Covers || d.Expired || d.Issuer != "Fake Partner CA" || len(d.DUIDs) != 2 || d.DUIDs[0] != duidA || d.DUIDs[1] != duidB || d.DaysLeft < 360 {
		t.Errorf("distributor: %+v", d)
	}
	if runtime.GOOS != "windows" {
		for _, name := range []string{"author.key", "distributor.key"} {
			fi, err := os.Stat(filepath.Join(r.Dir(), name))
			if err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("%s: %v, %v", name, fi.Mode().Perm(), err)
			}
		}
		if fi, _ := os.Stat(r.Dir()); fi.Mode().Perm() != 0o700 {
			t.Errorf("the folder is %v", fi.Mode().Perm())
		}
	}

	if err := r.Build(); err != nil {
		t.Fatal(err)
	}
	st = r.State()
	if !st.Package.Present || st.Package.Stale || st.Package.Version != r.Info().Version {
		t.Fatalf("package: %+v", st.Package)
	}
	p, err := r.PackageFile("TessEM32dx.wgt")
	if err != nil {
		t.Fatal(err)
	}
	pkg, _ := os.ReadFile(p)
	if len(pkg) != st.Package.Size {
		t.Errorf("size on disk %d, recorded %d", len(pkg), st.Package.Size)
	}
	rep, err := wgt.Check(pkg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Author.Subject.CommonName != "Tesserae EM32DX" || rep.Distributor.Subject.CommonName != "TizenSDK" {
		t.Errorf("signed by %q and %q", rep.Author.Subject.CommonName, rep.Distributor.Subject.CommonName)
	}
	files := unzip(t, pkg)
	var cfg map[string]any
	if err := json.Unmarshal(files["config.json"], &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["serverUrl"] != "https://dash.example" || cfg["fwVersion"] != r.Info().Version {
		t.Errorf("config.json: %v", cfg)
	}
	for _, name := range []string{"config.xml", "index.html", "js/main.js", "js/platform/tizen.js", "author-signature.xml", "signature1.xml"} {
		if _, ok := files[name]; !ok {
			t.Errorf("the package lacks %s", name)
		}
	}
	sssp, _ := os.ReadFile(filepath.Join(filepath.Dir(p), "sssp_config.xml"))
	if !strings.Contains(string(sssp), "<size>"+strconv.Itoa(len(pkg))+"</size>") || !strings.Contains(string(sssp), "<ver>"+r.Info().Version+"</ver>") {
		t.Errorf("sssp_config.xml: %s", sssp)
	}

	// the two CA certificates travel in the signatures
	if !bytes.Contains(files["signature1.xml"], []byte("<X509Certificate>")) || bytes.Count(files["signature1.xml"], []byte("<X509Certificate>")) != 2 {
		t.Error("signature1.xml does not carry two certificates")
	}

	// new answers make the package stale, and an empty address leaves the key out
	r.settings(t, "", duidA, duidB)
	if !r.State().Package.Stale {
		t.Error("a changed address did not mark the package as out of date")
	}
	if err := r.Build(); err != nil {
		t.Fatal(err)
	}
	pkg, _ = os.ReadFile(p)
	if strings.Contains(string(unzip(t, pkg)["config.json"]), "serverUrl") {
		t.Error("an empty address still wrote a serverUrl")
	}
}

func TestTheAuthorCertificateIsKept(t *testing.T) {
	r := newRig(t)
	r.settings(t, "", duidA)
	r.signedIn(t)
	if err := r.Certificates(); err != nil {
		t.Fatal(err)
	}
	author1, _ := os.ReadFile(filepath.Join(r.Dir(), "author.crt"))
	dist1, _ := os.ReadFile(filepath.Join(r.Dir(), "distributor.crt"))
	r.settings(t, "", duidA, duidB)
	if st := r.State().Distributor; st.Covers {
		t.Error("the old certificate is said to cover the new panel")
	}
	if err := r.Build(); err == nil {
		t.Error("a package was built for a panel the certificate does not name")
	}
	if err := r.Certificates(); err != nil {
		t.Fatal(err)
	}
	author2, _ := os.ReadFile(filepath.Join(r.Dir(), "author.crt"))
	dist2, _ := os.ReadFile(filepath.Join(r.Dir(), "distributor.crt"))
	if !bytes.Equal(author1, author2) || r.samsung.AuthorCalls != 1 {
		t.Errorf("the author certificate was replaced (%d requests)", r.samsung.AuthorCalls)
	}
	if bytes.Equal(dist1, dist2) {
		t.Error("the distributor certificate was not renewed")
	}
	if err := r.Build(); err != nil {
		t.Fatal(err)
	}

	// a damaged author certificate is reported, never silently replaced
	if err := os.WriteFile(filepath.Join(r.Dir(), "author.crt"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Certificates(); err == nil || r.samsung.AuthorCalls != 1 {
		t.Errorf("a damaged author certificate: err=%v, requests=%d", err, r.samsung.AuthorCalls)
	}

	// nor is a key whose certificate has gone missing (a backup of the
	// certificate still belongs to that key), or the other way round
	keyBefore, _ := os.ReadFile(filepath.Join(r.Dir(), "author.key"))
	if err := os.Remove(filepath.Join(r.Dir(), "author.crt")); err != nil {
		t.Fatal(err)
	}
	err := r.Certificates()
	keyAfter, _ := os.ReadFile(filepath.Join(r.Dir(), "author.key"))
	if err == nil || r.samsung.AuthorCalls != 1 || !bytes.Equal(keyBefore, keyAfter) {
		t.Errorf("a key without its certificate: err=%v, requests=%d, key kept=%v", err, r.samsung.AuthorCalls, bytes.Equal(keyBefore, keyAfter))
	}
	if st := r.State(); st.Author.Present || st.Author.Problem == "" {
		t.Errorf("the page is not told about the half-kept author certificate: %+v", st.Author)
	}
	if err := r.Build(); err == nil || !strings.Contains(err.Error(), "author.crt is missing") {
		t.Errorf("building with half an author certificate: %v", err)
	}
	if err := os.WriteFile(filepath.Join(r.Dir(), "author.crt"), author1, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(r.Dir(), "author.key")); err != nil {
		t.Fatal(err)
	}
	if err := r.Certificates(); err == nil || r.samsung.AuthorCalls != 1 {
		t.Errorf("a certificate without its key: err=%v, requests=%d", err, r.samsung.AuthorCalls)
	}
	// with both back, everything works again
	if err := os.WriteFile(filepath.Join(r.Dir(), "author.key"), keyBefore, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Certificates(); err != nil || r.samsung.AuthorCalls != 1 {
		t.Errorf("after restoring both files: err=%v, requests=%d", err, r.samsung.AuthorCalls)
	}
	if err := r.Build(); err != nil {
		t.Error(err)
	}
	if left, _ := filepath.Glob(filepath.Join(r.Dir(), "*.tmp")); len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
}

func TestSamsungsRefusalIsPassedOnAndNothingIsKept(t *testing.T) {
	r := newRig(t)
	r.settings(t, "", duidA)
	r.signedIn(t)
	r.samsung.Refuse = &samsung.Error{Status: 400, Message: "Samsung refused (HTTP 400, code 17): Partner is not allowed for this account"}
	err := r.Certificates()
	if err == nil || !strings.Contains(err.Error(), "Partner is not allowed for this account") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Error("the token is in the error text")
	}
	if st := r.State(); st.Author.Present || st.Distributor.Present {
		t.Errorf("certificates were kept: %+v %+v", st.Author, st.Distributor)
	}
}

func TestACertificateFromTheWrongIssuerIsRefused(t *testing.T) {
	r := newRig(t)
	r.settings(t, "", duidA)
	r.signedIn(t)
	r.samsung.Partner = fake.NewCA("Fake Public CA") // Samsung answers at another level
	err := r.Certificates()
	if err == nil || !strings.Contains(err.Error(), "Fake Public CA") {
		t.Fatalf("got %v", err)
	}
	if r.State().Distributor.Present {
		t.Error("the certificate was kept")
	}
}

func TestAnExpiredCertificateDoesNotBuild(t *testing.T) {
	r := newRig(t)
	r.settings(t, "", duidA)
	r.signedIn(t)
	if err := r.Certificates(); err != nil {
		t.Fatal(err)
	}
	r.Now = func() time.Time { return time.Now().Add(366 * 24 * time.Hour) }
	if err := r.Build(); err == nil || !strings.Contains(err.Error(), "ran out") {
		t.Fatalf("got %v", err)
	}
	if st := r.State().Distributor; !st.Expired {
		t.Errorf("state: %+v", st)
	}
}

func TestSignInThatFails(t *testing.T) {
	r := newRig(t)
	if _, err := r.BeginSignIn(); err != nil {
		t.Fatal(err)
	}
	if st := r.State().SignIn.State; st != "waiting" {
		t.Fatalf("state %q", st)
	}
	first := r.signIn
	if _, err := r.BeginSignIn(); err != nil || r.signIn != first {
		t.Error("a second press opened a second listener")
	}
	r.signIn.Finish(samsung.Session{}, errors.New("no sign-in arrived in time"))
	for i := 0; i < 200 && r.State().SignIn.State == "waiting"; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if st := r.State().SignIn; st.State != "failed" || !strings.Contains(st.Error, "in time") {
		t.Fatalf("state: %+v", st)
	}
	r.signedIn(t)
	r.ForgetSignIn()
	if st := r.State().SignIn.State; st != "none" {
		t.Errorf("after forgetting: %q", st)
	}
}

func TestInstallAddressServesTwoFilesOnly(t *testing.T) {
	r := newRig(t)
	r.settings(t, "", duidA)
	if err := r.StartInstall(); err == nil {
		t.Error("the install address started without a package")
	}
	r.signedIn(t)
	if err := r.Certificates(); err != nil {
		t.Fatal(err)
	}
	if err := r.Build(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(r.InstallHandler())
	defer srv.Close()
	get := func(method, path string) (*http.Response, []byte) {
		req, _ := http.NewRequest(method, srv.URL+path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, body
	}
	resp, body := get("GET", "/install/sssp_config.xml")
	if resp.StatusCode != 200 || resp.ContentLength != int64(len(body)) || !strings.Contains(string(body), "<widgetname>TessEM32dx</widgetname>") {
		t.Errorf("sssp_config.xml: %d, length %d", resp.StatusCode, resp.ContentLength)
	}
	resp, body = get("GET", "/install/TessEM32dx.wgt")
	if resp.StatusCode != 200 || resp.ContentLength != int64(r.State().Package.Size) || len(body) != r.State().Package.Size {
		t.Errorf("package: %d, length %d", resp.StatusCode, resp.ContentLength)
	}
	if resp, _ := get("HEAD", "/install/TessEM32dx.wgt"); resp.StatusCode != 200 || resp.ContentLength != int64(r.State().Package.Size) {
		t.Errorf("HEAD: %d, length %d", resp.StatusCode, resp.ContentLength)
	}
	for _, path := range []string{"/install/build.json", "/install/", "/install/../author.key", "/install/%2e%2e/author.key", "/author.key", "/", "/install/package/build.json"} {
		if resp, body := get("GET", path); resp.StatusCode == 200 || bytes.Contains(body, []byte("PRIVATE KEY")) {
			t.Errorf("%s answered %d", path, resp.StatusCode)
		}
	}
	if resp, _ := get("POST", "/install/sssp_config.xml"); resp.StatusCode != 405 {
		t.Errorf("POST answered %d", resp.StatusCode)
	}
	hits := r.State().Install.Hits
	if len(hits) < 4 || hits[0].File != "install/sssp_config.xml" || hits[0].Status != 200 || hits[0].From == "" {
		t.Errorf("hits: %+v", hits)
	}
}

func TestStateCarriesNoSecrets(t *testing.T) {
	r := newRig(t)
	r.settings(t, "https://dash.example", duidA)
	r.signedIn(t)
	if err := r.Certificates(); err != nil {
		t.Fatal(err)
	}
	if err := r.Build(); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(r.State())
	for _, secret := range []string{token, "uid-1", "dana@example.com", "PRIVATE KEY"} {
		if bytes.Contains(data, []byte(secret)) {
			t.Errorf("the state carries %q", secret)
		}
	}
}
