// Package samsung talks to Samsung's certificate service the way Samsung's
// own Certificate Manager does: a sign-in in the browser whose result comes
// back to this computer, then one request per certificate.
//
// The addresses, form fields and sign-in parameters are those of Samsung's
// Certificate Extension 2.0.75, as documented in
// github.com/gifflet/tizen-cert-cli (docs/SAMSUNG-CERT-API-SPEC.md, MIT).
// Samsung publishes no description of this service, so it can change.
package samsung

import (
	"bytes"
	"context"
	"crypto/x509"
	"embed"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// SignInURL is the page Samsung's tool opens. Samsung posts the result
	// to http://localhost:4794/signin/callback, which is fixed on its side.
	SignInURL = "https://account.samsung.com/mobile/account/check.do" +
		"?serviceID=v285zxnl3h&actionID=StartOAuth2&accessToken=Y" +
		"&redirect_uri=http://localhost:4794/signin/callback"

	callbackPort = "4794"
	callbackPath = "/signin/callback"

	Partner = "Partner"
	Public  = "Public"
)

// Session is what a sign-in yields. It is kept in memory only.
type Session struct {
	AccessToken string
	UserID      string
	Email       string
}

// SignIn is a sign-in that is waiting for Samsung's answer.
type SignIn struct {
	done    chan struct{}
	once    sync.Once
	session Session
	err     error
	servers []*http.Server
}

// StartSignIn opens the listener Samsung's page posts to. It gives up after
// timeout. The caller opens SignInURL in the person's browser.
func StartSignIn(timeout time.Duration) (*SignIn, error) {
	s := &SignIn{done: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc(callbackPath, s.handle)
	// A browser may resolve "localhost" to either address.
	var firstErr error
	for _, host := range []string{"127.0.0.1", "[::1]"} {
		l, err := net.Listen("tcp", host+":"+callbackPort)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		s.servers = append(s.servers, srv)
		go func() { _ = srv.Serve(l) }()
	}
	if len(s.servers) == 0 {
		return nil, fmt.Errorf("port %s on this computer is in use, and Samsung's sign-in can only answer there (is Certificate Manager open?): %w", callbackPort, firstErr)
	}
	go func() {
		select {
		case <-s.done:
		case <-time.After(timeout):
			s.finish(Session{}, errors.New("no sign-in arrived in time"))
		}
	}()
	return s, nil
}

func (s *SignIn) handle(w http.ResponseWriter, r *http.Request) {
	sess, err := ParseCallback(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, page("Sign-in did not complete", "Samsung's answer could not be read. Go back to the setup page and try again."))
		return // a stray request must not end the wait
	}
	fmt.Fprint(w, page("Signed in", "You can close this tab and go back to the setup page."))
	s.finish(sess, nil)
}

func page(title, text string) string {
	return "<!doctype html><meta charset=utf-8><title>" + title + "</title>" +
		"<body style=\"font:16px system-ui,sans-serif;margin:3em auto;max-width:32em\"><h2>" + title + "</h2><p>" + text + "</p></body>"
}

func (s *SignIn) finish(sess Session, err error) {
	s.once.Do(func() {
		s.session, s.err = sess, err
		close(s.done)
		go func() {
			time.Sleep(500 * time.Millisecond) // let the answer page go out
			for _, srv := range s.servers {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = srv.Shutdown(ctx)
				cancel()
			}
		}()
	})
}

// Cancel ends the wait.
func (s *SignIn) Cancel() { s.finish(Session{}, errors.New("sign-in cancelled")) }

// Done is closed when the sign-in has ended, one way or the other.
func (s *SignIn) Done() <-chan struct{} { return s.done }

// Result is valid once Done is closed.
func (s *SignIn) Result() (Session, error) { return s.session, s.err }

// ParseCallback reads Samsung's post. Its "code" field is not an OAuth code:
// it holds a JSON object with the finished token.
func ParseCallback(r *http.Request) (Session, error) {
	if r.Method != http.MethodPost {
		return Session{}, errors.New("not a POST")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return Session{}, err
	}
	values, err := url.ParseQuery(string(body))
	if err != nil {
		return Session{}, err
	}
	code := values.Get("code")
	if code == "" {
		return Session{}, errors.New("no code field")
	}
	var p struct {
		AccessToken string `json:"access_token"`
		UserID      string `json:"userId"`
		Email       string `json:"inputEmailID"`
	}
	if err := json.Unmarshal([]byte(code), &p); err != nil {
		return Session{}, errors.New("the code field is not JSON")
	}
	if p.AccessToken == "" || p.UserID == "" {
		return Session{}, errors.New("no token or user id in the answer")
	}
	return Session{AccessToken: p.AccessToken, UserID: p.UserID, Email: p.Email}, nil
}

// Client issues certificates. The zero value uses Samsung's addresses.
type Client struct {
	HTTP             *http.Client
	AuthorURL        string
	DistributorURL   string // v3: the certificate
	DeviceProfileURL string // v1: called first by Samsung's tool
}

const (
	authorURL        = "https://svdca.samsungqbe.com/apis/v3/authors"
	distributorURL   = "https://svdca.samsungqbe.com/apis/v3/distributors"
	deviceProfileURL = "https://svdca.samsungqbe.com/apis/v1/distributors"
)

func (c *Client) client() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 40 * time.Second}
}

func pick(v, def string) string {
	if v != "" {
		return v
	}
	return def
}

// IssueAuthor returns the author certificate as PEM.
func (c *Client) IssueAuthor(s Session, csrPEM []byte) ([]byte, error) {
	if c == nil {
		c = &Client{}
	}
	return c.post(pick(c.AuthorURL, authorURL), [][2]string{
		{"access_token", s.AccessToken}, {"user_id", s.UserID}, {"platform", "VD"},
	}, "author.csr", csrPEM)
}

// IssueDistributor returns the distributor certificate as PEM. Samsung's
// tool asks the older address for a device profile first and does not use
// the answer for TVs. The same call is made here, and since the certificate
// does not depend on it (tested 2027-01-01), its failure is not fatal.
func (c *Client) IssueDistributor(s Session, csrPEM []byte, privilege string) ([]byte, error) {
	if c == nil {
		c = &Client{}
	}
	if privilege != Partner && privilege != Public {
		return nil, fmt.Errorf("unknown privilege level %q", privilege)
	}
	fields := [][2]string{
		{"access_token", s.AccessToken}, {"user_id", s.UserID},
		{"privilege_level", privilege}, {"developer_type", "Individual"}, {"platform", "VD"},
	}
	_, _ = c.post(pick(c.DeviceProfileURL, deviceProfileURL), fields, "distributor.csr", csrPEM)
	return c.post(pick(c.DistributorURL, distributorURL), fields, "distributor.csr", csrPEM)
}

// Body builds the form exactly as Samsung's tool writes it: the boundary is
// the literal "*****", text parts carry a type, the request part does not.
func Body(fields [][2]string, csrName string, csr []byte) []byte {
	var b bytes.Buffer
	for _, f := range fields {
		b.WriteString("--*****\r\nContent-Type: text/plain; charset=utf-8\r\n")
		b.WriteString("Content-Disposition: form-data; name=" + f[0] + "\r\n\r\n" + f[1] + "\r\n")
	}
	b.WriteString("--*****\r\nContent-Disposition: form-data; name=csr; filename=" + csrName +
		"; filename*=utf-8''" + csrName + "\r\n\r\n")
	b.Write(csr)
	b.WriteString("\r\n--*****--\r\n")
	return b.Bytes()
}

// An Error is Samsung's refusal, in its own words where it gave any.
type Error struct {
	Status  int
	Code    int
	Message string
}

func (e *Error) Error() string { return e.Message }

func (c *Client) post(addr string, fields [][2]string, csrName string, csr []byte) ([]byte, error) {
	req, err := http.NewRequest(http.MethodPost, addr, bytes.NewReader(Body(fields, csrName, csr)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", `multipart/form-data; boundary="*****"`)
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("Samsung's certificate service did not answer: %w", scrub(err))
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		if !bytes.Contains(payload, []byte("-----BEGIN")) && !bytes.HasPrefix(bytes.TrimSpace(payload), []byte("<")) {
			return nil, &Error{Status: 200, Message: "Samsung answered without a certificate: " + clip(payload)}
		}
		return payload, nil
	}
	e := &Error{Status: resp.StatusCode}
	var parsed struct {
		Error struct {
			Status      int    `json:"status"`
			Code        int    `json:"code"`
			Description string `json:"description"`
		} `json:"error"`
	}
	_ = json.Unmarshal(payload, &parsed)
	e.Code = parsed.Error.Code
	switch {
	case resp.StatusCode == http.StatusForbidden:
		e.Message = "Samsung says there were too many requests. Wait a while and try again."
	case parsed.Error.Status == 401 && parsed.Error.Code == 303:
		e.Message = "The Samsung account has no e-mail address on file. Add one at https://account.samsung.com/membership/getProfileInfo.do and try again."
	case parsed.Error.Description != "":
		e.Message = fmt.Sprintf("Samsung refused (HTTP %d, code %d): %s", resp.StatusCode, parsed.Error.Code, parsed.Error.Description)
	default:
		e.Message = fmt.Sprintf("Samsung refused (HTTP %d): %s", resp.StatusCode, clip(payload))
	}
	return nil, e
}

func clip(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// scrub keeps an address with its query out of an error text.
func scrub(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

//go:embed ca/vd_tizen_dev_author_ca.cer ca/vd_tizen_dev_partner2.crt
var caFiles embed.FS

// AuthorCA is the certificate that signs author certificates for TVs. It
// goes into the package's signature after the author certificate.
func AuthorCA() *x509.Certificate { return mustCA("ca/vd_tizen_dev_author_ca.cer") }

// PartnerCA signs distributor certificates at Partner level.
func PartnerCA() *x509.Certificate { return mustCA("ca/vd_tizen_dev_partner2.crt") }

func mustCA(name string) *x509.Certificate {
	data, err := caFiles.ReadFile(name)
	if err != nil {
		panic(err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		panic(name + " is not PEM")
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		panic(err)
	}
	return c
}
