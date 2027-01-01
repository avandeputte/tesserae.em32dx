package web

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	em32dx "github.com/avandeputte/tesserae.em32dx"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/engine"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/fake"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/samsung"
)

type rig struct {
	t      *testing.T
	srv    *Server
	http   *httptest.Server
	signIn *fake.SignIn
}

func newRig(t *testing.T) *rig {
	e, err := engine.New(filepath.Join(t.TempDir(), "data"), em32dx.AppFS, "app")
	if err != nil {
		t.Fatal(err)
	}
	fs := fake.NewSamsung()
	r := &rig{t: t}
	e.Issuer, e.AuthorCA, e.DistributorCA, e.SDB = fs, fs.Author.Cert, fs.Partner.Cert, ""
	e.StartSignIn = func(time.Duration) (engine.PendingSignIn, error) {
		r.signIn = fake.NewSignIn()
		return r.signIn, nil
	}
	r.srv = New(e, "test")
	r.http = httptest.NewServer(r.srv.Handler())
	t.Cleanup(r.http.Close)
	return r
}

type answer struct {
	status int
	body   []byte
	reply  struct {
		Error string        `json:"error"`
		URL   string        `json:"url"`
		State *engine.State `json:"state"`
	}
}

func (r *rig) call(method, path, token, host string, body any) answer {
	r.t.Helper()
	var rd io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		rd = bytes.NewReader(data)
	}
	req, _ := http.NewRequest(method, r.http.URL+path, rd)
	if token != "" {
		req.Header.Set("X-Setup-Token", token)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	a := answer{status: resp.StatusCode}
	a.body, _ = io.ReadAll(resp.Body)
	_ = json.Unmarshal(a.body, &a.reply)
	return a
}

func (r *rig) api(method, path string, body any) answer {
	return r.call(method, "/api/"+path, r.srv.Token(), "", body)
}

func TestThePageCarriesItsTokenAndAStrictPolicy(t *testing.T) {
	r := newRig(t)
	resp, err := http.Get(r.http.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `content="`+r.srv.Token()+`"`) || strings.Contains(string(body), "{{") {
		t.Error("the page does not carry its token, or a placeholder is left")
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe") {
		t.Errorf("policy: %s", csp)
	}
	for _, path := range []string{"/app.js", "/app.css"} {
		if a := r.call("GET", path, "", "", nil); a.status != 200 || len(a.body) < 500 {
			t.Errorf("%s: %d", path, a.status)
		}
	}
	for _, path := range []string{"/static/index.html", "/author.key", "/../data/author.key"} {
		if a := r.call("GET", path, "", "", nil); a.status == 200 {
			t.Errorf("%s was served", path)
		}
	}
}

func TestTheAPINeedsTheTokenAndALocalName(t *testing.T) {
	r := newRig(t)
	if a := r.call("GET", "/api/state", "", "", nil); a.status != http.StatusForbidden {
		t.Errorf("no token: %d", a.status)
	}
	if a := r.call("GET", "/api/state", "wrong", "", nil); a.status != http.StatusForbidden {
		t.Errorf("wrong token: %d", a.status)
	}
	if a := r.call("POST", "/api/build", "", "", nil); a.status != http.StatusForbidden {
		t.Errorf("a post without a token: %d", a.status)
	}
	// another site's name pointed at this computer
	for _, path := range []string{"/", "/api/state"} {
		if a := r.call("GET", path, r.srv.Token(), "evil.example:8791", nil); a.status != http.StatusForbidden {
			t.Errorf("%s under a foreign name: %d", path, a.status)
		}
	}
	if a := r.call("GET", "/api/state", r.srv.Token(), "localhost:8791", nil); a.status != 200 {
		t.Errorf("localhost: %d", a.status)
	}
	if a := r.api("GET", "state", nil); a.status != 200 || a.reply.State == nil || a.reply.State.App.Package != "TessEM32dx" {
		t.Errorf("state: %d %s", a.status, a.body)
	}
	if a := r.api("GET", "nothing", nil); a.status != 404 {
		t.Errorf("unknown path: %d", a.status)
	}
	if a := r.api("GET", "build", nil); a.status != 404 {
		t.Errorf("a GET on an action: %d", a.status)
	}
}

func TestTheWholeRunThroughTheAPI(t *testing.T) {
	r := newRig(t)
	if a := r.api("POST", "settings", map[string]any{"serverUrl": "nonsense", "duids": []string{"ABCDEFGHJK123"}}); a.status != 422 || a.reply.Error == "" || a.reply.State == nil {
		t.Fatalf("bad settings: %d %s", a.status, a.body)
	}
	if a := r.api("POST", "settings", map[string]any{"serverUrl": "http://192.168.1.4:8765/", "duids": []string{"ABCDEFGHJK123"}}); a.status != 200 || a.reply.State.Settings.ServerURL != "http://192.168.1.4:8765" {
		t.Fatalf("settings: %d %s", a.status, a.body)
	}
	if a := r.api("POST", "certificates", nil); a.status != 422 || !strings.Contains(a.reply.Error, "sign in") {
		t.Fatalf("certificates before sign-in: %d %s", a.status, a.body)
	}
	if a := r.api("GET", "file/package", nil); a.status != 404 {
		t.Errorf("a package before the build: %d", a.status)
	}
	a := r.api("POST", "signin", nil)
	if a.status != 200 || !strings.HasPrefix(a.reply.URL, "https://account.samsung.com/") || a.reply.State.SignIn.State != "waiting" {
		t.Fatalf("signin: %d %s", a.status, a.body)
	}
	r.signIn.Finish(samsung.Session{AccessToken: "SECRET-TOKEN", UserID: "uid", Email: "dana@example.com"}, nil)
	for i := 0; i < 200; i++ {
		if a = r.api("GET", "state", nil); a.reply.State.SignIn.State == "done" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if a.reply.State.SignIn.State != "done" {
		t.Fatalf("sign-in state: %s", a.body)
	}
	if a := r.api("POST", "certificates", nil); a.status != 200 || !a.reply.State.Distributor.Covers {
		t.Fatalf("certificates: %d %s", a.status, a.body)
	}
	a = r.api("POST", "build", nil)
	if a.status != 200 || !a.reply.State.Package.Present {
		t.Fatalf("build: %d %s", a.status, a.body)
	}
	if bytes.Contains(a.body, []byte("SECRET-TOKEN")) || bytes.Contains(a.body, []byte("dana@example.com")) {
		t.Error("the answer carries the token or the e-mail address")
	}
	size := a.reply.State.Package.Size
	if a := r.api("GET", "file/package", nil); a.status != 200 || len(a.body) != size || !bytes.HasPrefix(a.body, []byte("PK")) {
		t.Errorf("package download: %d, %d bytes", a.status, len(a.body))
	}
	if a := r.api("GET", "file/sssp_config.xml", nil); a.status != 200 || !bytes.Contains(a.body, []byte("<widgetname>TessEM32dx</widgetname>")) {
		t.Errorf("sssp download: %d", a.status)
	}
	if a := r.call("GET", "/api/file/package", "", "", nil); a.status != http.StatusForbidden {
		t.Errorf("a download without the token: %d", a.status)
	}
	if a := r.api("POST", "signout", nil); a.status != 200 || a.reply.State.SignIn.State != "none" {
		t.Errorf("signout: %d %s", a.status, a.body)
	}
}
