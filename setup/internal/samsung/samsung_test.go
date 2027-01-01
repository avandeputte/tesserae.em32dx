package samsung

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestBodyIsSpelledAsSamsungsToolSpellsIt(t *testing.T) {
	got := string(Body([][2]string{{"access_token", "TOK"}, {"platform", "VD"}}, "author.csr", []byte("CSR")))
	want := "--*****\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Disposition: form-data; name=access_token\r\n\r\nTOK\r\n" +
		"--*****\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Disposition: form-data; name=platform\r\n\r\nVD\r\n" +
		"--*****\r\nContent-Disposition: form-data; name=csr; filename=author.csr; filename*=utf-8''author.csr\r\n\r\nCSR\r\n--*****--\r\n"
	if got != want {
		t.Fatalf("body:\n%q", got)
	}
}

type call struct {
	path   string
	fields map[string]string
}

func fakeService(t *testing.T, answer func(path string) (int, string)) (*Client, *[]call) {
	t.Helper()
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ct := r.Header.Get("Content-Type"); ct != `multipart/form-data; boundary="*****"` {
			t.Errorf("content type %q", ct)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("the form does not parse: %v", err)
		}
		c := call{path: r.URL.Path, fields: map[string]string{}}
		for k, v := range r.MultipartForm.Value {
			c.fields[k] = v[0]
		}
		if fh := r.MultipartForm.File["csr"]; len(fh) == 1 {
			f, _ := fh[0].Open()
			data, _ := io.ReadAll(f)
			c.fields["csr"] = fh[0].Filename + ":" + string(data)
		}
		calls = append(calls, c)
		status, body := answer(r.URL.Path)
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return &Client{AuthorURL: srv.URL + "/v3/authors", DistributorURL: srv.URL + "/v3/distributors", DeviceProfileURL: srv.URL + "/v1/distributors"}, &calls
}

const fakeCert = "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"

func TestIssue(t *testing.T) {
	c, calls := fakeService(t, func(path string) (int, string) {
		if path == "/v1/distributors" {
			return 200, "<profile/>"
		}
		return 200, fakeCert
	})
	s := Session{AccessToken: "TOK", UserID: "uid", Email: "dana@example.com"}
	if got, err := c.IssueAuthor(s, []byte("A")); err != nil || string(got) != fakeCert {
		t.Fatalf("author: %q, %v", got, err)
	}
	if got, err := c.IssueDistributor(s, []byte("D"), Partner); err != nil || string(got) != fakeCert {
		t.Fatalf("distributor: %q, %v", got, err)
	}
	if len(*calls) != 3 {
		t.Fatalf("%d calls, want 3", len(*calls))
	}
	a, d1, d3 := (*calls)[0], (*calls)[1], (*calls)[2]
	if a.path != "/v3/authors" || a.fields["access_token"] != "TOK" || a.fields["user_id"] != "uid" || a.fields["platform"] != "VD" || a.fields["csr"] != "author.csr:A" {
		t.Errorf("author call: %+v", a)
	}
	if _, has := a.fields["privilege_level"]; has {
		t.Error("the author call carries a privilege level")
	}
	if d1.path != "/v1/distributors" || d3.path != "/v3/distributors" {
		t.Errorf("distributor calls went to %s then %s", d1.path, d3.path)
	}
	for _, d := range []call{d1, d3} {
		if d.fields["privilege_level"] != "Partner" || d.fields["developer_type"] != "Individual" || d.fields["platform"] != "VD" || d.fields["csr"] != "distributor.csr:D" {
			t.Errorf("distributor call: %+v", d)
		}
	}
	if _, err := c.IssueDistributor(s, []byte("D"), "partner"); err == nil {
		t.Error("a misspelled privilege level was sent")
	}
}

func TestRefusalsAreReadable(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{403, "nope", "too many requests"},
		{401, `{"error":{"name":"x","status":401,"code":303,"description":"d"}}`, "no e-mail address"},
		{400, `{"error":{"name":"x","status":400,"code":17,"description":"Partner is not allowed for this account"}}`, "Partner is not allowed for this account"},
		{500, "<html>oops</html>", "HTTP 500"},
		{200, "welcome", "without a certificate"},
	}
	for _, tc := range cases {
		c, _ := fakeService(t, func(string) (int, string) { return tc.status, tc.body })
		_, err := c.IssueAuthor(Session{AccessToken: "SECRET-TOKEN", UserID: "u"}, []byte("A"))
		var se *Error
		if err == nil || !errors.As(err, &se) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%d %q: got %v", tc.status, tc.body, err)
		}
		if err != nil && strings.Contains(err.Error(), "SECRET-TOKEN") {
			t.Errorf("the token is in the error text: %v", err)
		}
	}
}

func TestParseCallback(t *testing.T) {
	post := func(body string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/signin/callback", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	code := `{"access_token":"TOK","userId":"uid","inputEmailID":"dana@example.com","access_token_expires_in":"1"}`
	s, err := ParseCallback(post("code=" + url.QueryEscape(code) + "&state=x"))
	if err != nil || s.AccessToken != "TOK" || s.UserID != "uid" || s.Email != "dana@example.com" {
		t.Fatalf("got %+v, %v", s, err)
	}
	for _, bad := range []string{"", "code=", "code=notjson", "code=" + url.QueryEscape(`{"userId":"u"}`), "other=1"} {
		if _, err := ParseCallback(post(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if _, err := ParseCallback(httptest.NewRequest(http.MethodGet, "/signin/callback?code="+url.QueryEscape(code), nil)); err == nil {
		t.Error("a GET was accepted")
	}
}

func TestSignInListener(t *testing.T) {
	s, err := StartSignIn(5 * time.Second)
	if err != nil {
		t.Skipf("port 4794 is not free here: %v", err)
	}
	defer s.Cancel()
	// a stray request must not end the wait
	if resp, err := http.Post("http://127.0.0.1:4794/signin/callback", "application/x-www-form-urlencoded", strings.NewReader("x=1")); err == nil {
		resp.Body.Close()
	}
	select {
	case <-s.Done():
		t.Fatal("a stray request ended the sign-in")
	case <-time.After(100 * time.Millisecond):
	}
	code := `{"access_token":"TOK","userId":"uid","inputEmailID":"dana@example.com"}`
	resp, err := http.PostForm("http://127.0.0.1:4794/signin/callback", url.Values{"code": {code}})
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(page), "Signed in") {
		t.Errorf("answer page: %s", page)
	}
	select {
	case <-s.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the sign-in did not finish")
	}
	if sess, err := s.Result(); err != nil || sess.AccessToken != "TOK" {
		t.Fatalf("got %+v, %v", sess, err)
	}
}

func TestSignInTimesOut(t *testing.T) {
	var s *SignIn
	var err error
	for i := 0; i < 30; i++ { // the listener of the test before takes a moment to go
		if s, err = StartSignIn(50 * time.Millisecond); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Skipf("port 4794 is not free here: %v", err)
	}
	select {
	case <-s.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("no timeout")
	}
	if _, err := s.Result(); err == nil {
		t.Error("a timeout gave a session")
	}
	time.Sleep(700 * time.Millisecond) // let the port go before the next test
}

func TestEmbeddedCAs(t *testing.T) {
	if cn := PartnerCA().Subject.CommonName; cn != "VD DEVELOPER Partner CA Class" {
		t.Errorf("partner CA is %q", cn)
	}
	if cn := AuthorCA().Subject.CommonName; cn != "Samsung VD Author CA" {
		t.Errorf("author CA is %q", cn)
	}
}

func TestTheOlderDistributorCallMayFail(t *testing.T) {
	c, calls := fakeService(t, func(path string) (int, string) {
		if path == "/v1/distributors" {
			return 500, "gone"
		}
		return 200, fakeCert
	})
	got, err := c.IssueDistributor(Session{AccessToken: "T", UserID: "u"}, []byte("D"), Partner)
	if err != nil || string(got) != fakeCert || len(*calls) != 2 {
		t.Fatalf("got %q, %v after %d calls", got, err, len(*calls))
	}
}
