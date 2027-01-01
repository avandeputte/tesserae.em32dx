// Package engine is the setup program without its page: it keeps the keys
// and certificates, asks Samsung for new ones, builds and signs the package,
// and serves it to the panel.
package engine

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	_ "crypto/sha1" // certificate signatures
	"crypto/sha256"
	_ "crypto/sha512"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/avandeputte/tesserae.em32dx/setup/internal/panel"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/pki"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/samsung"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/wgt"
)

const DefaultInstallPort = 8790

// Settings are a person's answers. They hold nothing secret.
type Settings struct {
	ServerURL   string   `json:"serverUrl"`
	DUIDs       []string `json:"duids"`
	AuthorName  string   `json:"authorName"`
	InstallPort int      `json:"installPort"`
}

// Issuer is the part of Samsung's service the engine uses.
type Issuer interface {
	IssueAuthor(s samsung.Session, csrPEM []byte) ([]byte, error)
	IssueDistributor(s samsung.Session, csrPEM []byte, privilege string) ([]byte, error)
}

// A PendingSignIn is a sign-in that is waiting for Samsung's answer.
type PendingSignIn interface {
	Done() <-chan struct{}
	Result() (samsung.Session, error)
	Cancel()
}

type Engine struct {
	dir  string
	app  map[string][]byte
	info wgt.Info

	// replaceable in tests
	Issuer        Issuer
	Now           func() time.Time
	StartSignIn   func(time.Duration) (PendingSignIn, error)
	SDB           string
	AuthorCA      *x509.Certificate
	DistributorCA *x509.Certificate

	mu        sync.Mutex
	session   *samsung.Session
	pending   PendingSignIn
	signInErr string
	work      sync.Mutex // one long step at a time
	install   *http.Server
	port      int
	hits      []Hit
}

// New opens (and if need be creates) the folder dir and reads the app.
func New(dir string, appFS fs.FS, appDir string) (*Engine, error) {
	if err := os.MkdirAll(filepath.Join(dir, "package"), 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(dir, 0o700)
	app, err := wgt.ReadApp(appFS, appDir)
	if err != nil {
		return nil, err
	}
	info, err := wgt.ReadInfo(app["config.xml"])
	if err != nil {
		return nil, err
	}
	return &Engine{
		dir: dir, app: app, info: info,
		Issuer: &samsung.Client{},
		Now:    time.Now,
		StartSignIn: func(d time.Duration) (PendingSignIn, error) {
			s, err := samsung.StartSignIn(d)
			if err != nil {
				return nil, err
			}
			return s, nil
		},
		SDB:           panel.SDBPath(),
		AuthorCA:      samsung.AuthorCA(),
		DistributorCA: samsung.PartnerCA(),
	}, nil
}

func (e *Engine) Dir() string    { return e.dir }
func (e *Engine) Info() wgt.Info { return e.info }

func (e *Engine) path(name string) string { return filepath.Join(e.dir, name) }

func writeFile(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	_ = os.Chmod(tmp, mode)
	return os.Rename(tmp, path)
}

// ---- settings ----

func (e *Engine) Settings() Settings {
	var s Settings
	if data, err := os.ReadFile(e.path("settings.json")); err == nil {
		_ = json.Unmarshal(data, &s)
	}
	if s.InstallPort == 0 {
		s.InstallPort = DefaultInstallPort
	}
	if s.DUIDs == nil {
		s.DUIDs = []string{}
	}
	return s
}

// SaveSettings checks and keeps a person's answers.
func (e *Engine) SaveSettings(in Settings) (Settings, error) {
	url, err := wgt.CleanServerURL(in.ServerURL)
	if err != nil {
		return in, err
	}
	duids, err := pki.CleanDUIDs(in.DUIDs)
	if err != nil {
		return in, err
	}
	if in.InstallPort == 0 {
		in.InstallPort = DefaultInstallPort
	}
	if in.InstallPort < 1024 || in.InstallPort > 65535 {
		return in, errors.New("the port for the install address must be between 1024 and 65535")
	}
	out := Settings{ServerURL: url, DUIDs: duids, AuthorName: strings.TrimSpace(in.AuthorName), InstallPort: in.InstallPort}
	data, _ := json.MarshalIndent(out, "", "  ")
	return out, writeFile(e.path("settings.json"), append(data, '\n'), 0o600)
}

// ---- keys and certificates ----

type identity struct {
	key  *rsa.PrivateKey
	cert *x509.Certificate
}

// load reads a key and its certificate. Only when neither file exists is the
// answer os.ErrNotExist: one file without the other is damage, and must not
// look like a clean start (a fresh author certificate would then overwrite a
// key that a backup of the certificate still belongs to).
func (e *Engine) load(kind string) (*identity, error) {
	keyPEM, keyErr := os.ReadFile(e.path(kind + ".key"))
	certPEM, certErr := os.ReadFile(e.path(kind + ".crt"))
	noKey, noCert := errors.Is(keyErr, os.ErrNotExist), errors.Is(certErr, os.ErrNotExist)
	switch {
	case noKey && noCert:
		return nil, os.ErrNotExist
	case noKey:
		return nil, fmt.Errorf("%s.crt is there but %s.key is missing", kind, kind)
	case noCert:
		return nil, fmt.Errorf("%s.key is there but %s.crt is missing", kind, kind)
	case keyErr != nil:
		return nil, keyErr
	case certErr != nil:
		return nil, certErr
	}
	key, err := pki.ParseKeyPEM(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("%s.key: %w", kind, err)
	}
	certs, err := pki.ParseCertsPEM(certPEM)
	if err != nil {
		return nil, fmt.Errorf("%s.crt: %w", kind, err)
	}
	if !pki.MatchesKey(certs[0], key) {
		return nil, fmt.Errorf("%s.crt does not belong to %s.key", kind, kind)
	}
	return &identity{key, certs[0]}, nil
}

func (e *Engine) save(kind string, key *rsa.PrivateKey, certPEM []byte) error {
	keyPEM, err := pki.KeyPEM(key)
	if err != nil {
		return err
	}
	// Both files are written in full under temporary names before either
	// takes its real name, so a full disk cannot leave a key without its
	// certificate.
	keyPath, certPath := e.path(kind+".key"), e.path(kind+".crt")
	for _, f := range []struct {
		path string
		data []byte
	}{{keyPath, keyPEM}, {certPath, certPEM}} {
		if err := os.WriteFile(f.path+".tmp", f.data, 0o600); err != nil {
			os.Remove(keyPath + ".tmp")
			os.Remove(certPath + ".tmp")
			return err
		}
		_ = os.Chmod(f.path+".tmp", 0o600)
	}
	if err := os.Rename(keyPath+".tmp", keyPath); err != nil {
		return err
	}
	return os.Rename(certPath+".tmp", certPath)
}

// issued checks what Samsung sent back before anything is kept.
func issued(certPEM []byte, key *rsa.PrivateKey, ca *x509.Certificate, what string) (*x509.Certificate, error) {
	certs, err := pki.ParseCertsPEM(certPEM)
	if err != nil {
		return nil, fmt.Errorf("Samsung's answer for the %s certificate could not be read: %w", what, err)
	}
	c := certs[0]
	if !pki.MatchesKey(c, key) {
		return nil, fmt.Errorf("Samsung's %s certificate is for another key", what)
	}
	if err := signedBy(c, ca); err != nil {
		return nil, fmt.Errorf("the %s certificate is not signed by %q (it names %q as its issuer)", what, ca.Subject.CommonName, c.Issuer.CommonName)
	}
	return c, nil
}

// signedBy reports whether ca issued cert. The issuer's name has to match,
// and the signature is checked by hand: the package carries exactly this
// pair, so nothing else about the chain matters here.
func signedBy(cert, ca *x509.Certificate) error {
	if !bytes.Equal(cert.RawIssuer, ca.RawSubject) {
		return errors.New("another issuer")
	}
	pub, ok := ca.PublicKey.(*rsa.PublicKey)
	if !ok {
		return errors.New("the issuer's key is not RSA")
	}
	var h crypto.Hash
	switch cert.SignatureAlgorithm {
	case x509.SHA1WithRSA:
		h = crypto.SHA1
	case x509.SHA256WithRSA:
		h = crypto.SHA256
	case x509.SHA384WithRSA:
		h = crypto.SHA384
	case x509.SHA512WithRSA:
		h = crypto.SHA512
	default:
		return nil // a kind of signature this program cannot check; the name matched
	}
	hh := h.New()
	hh.Write(cert.RawTBSCertificate)
	return rsa.VerifyPKCS1v15(pub, h, hh.Sum(nil), cert.Signature)
}

func covers(cert *x509.Certificate, duids []string) bool {
	have := map[string]bool{}
	for _, d := range pki.DeviceIDs(cert) {
		have[d] = true
	}
	for _, d := range duids {
		if !have[d] {
			return false
		}
	}
	return len(duids) > 0
}

// Certificates asks Samsung for what is missing: an author certificate once
// (updates to an installed app must carry the same one, so it is never
// replaced here), and a Partner distributor certificate for the panels in
// the settings.
func (e *Engine) Certificates() error {
	e.work.Lock()
	defer e.work.Unlock()
	e.mu.Lock()
	sess := e.session
	e.mu.Unlock()
	if sess == nil {
		return errors.New("sign in with Samsung first")
	}
	set := e.Settings()
	duids, err := pki.CleanDUIDs(set.DUIDs)
	if err != nil {
		return err
	}

	if _, err := e.load("author"); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("the author certificate kept in %s cannot be used (%w). Updates must carry the same author certificate, so it is not replaced automatically: restore it from a backup, or move the author files away to start again with a fresh install", e.dir, err)
		}
		key, err := pki.NewKey()
		if err != nil {
			return err
		}
		// The name ends up inside every package this program signs, so the
		// account's e-mail address is not used for it.
		name := set.AuthorName
		if name == "" {
			name = "Tesserae EM32DX"
		}
		req, err := pki.AuthorCSR(key, name)
		if err != nil {
			return err
		}
		certPEM, err := e.Issuer.IssueAuthor(*sess, req)
		if err != nil {
			return fmt.Errorf("author certificate: %w", err)
		}
		if _, err := issued(certPEM, key, e.AuthorCA, "author"); err != nil {
			return err
		}
		if err := e.save("author", key, certPEM); err != nil {
			return err
		}
	}

	key, err := pki.NewKey()
	if err != nil {
		return err
	}
	req, err := pki.DistributorCSR(key, sess.Email, duids)
	if err != nil {
		return err
	}
	certPEM, err := e.Issuer.IssueDistributor(*sess, req, samsung.Partner)
	if err != nil {
		return fmt.Errorf("distributor certificate: %w", err)
	}
	cert, err := issued(certPEM, key, e.DistributorCA, "distributor")
	if err != nil {
		return err
	}
	if !covers(cert, duids) {
		return errors.New("Samsung's distributor certificate does not name every panel that was asked for")
	}
	return e.save("distributor", key, certPEM)
}

// ---- the package ----

type buildRecord struct {
	Version   string    `json:"version"`
	Size      int       `json:"size"`
	SHA256    string    `json:"sha256"`
	BuiltAt   time.Time `json:"builtAt"`
	ServerURL string    `json:"serverUrl"`
	DUIDs     []string  `json:"duids"`
}

func (e *Engine) wgtName() string { return e.info.Package + ".wgt" }

// Build signs the app for the panels in the settings.
func (e *Engine) Build() error {
	e.work.Lock()
	defer e.work.Unlock()
	set := e.Settings()
	duids, err := pki.CleanDUIDs(set.DUIDs)
	if err != nil {
		return err
	}
	author, err := e.load("author")
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("there is no author certificate yet: get the certificates first")
	} else if err != nil {
		return fmt.Errorf("the author certificate kept in %s cannot be used: %w", e.dir, err)
	}
	dist, err := e.load("distributor")
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("there is no distributor certificate yet: get the certificates first")
	} else if err != nil {
		return fmt.Errorf("the distributor certificate cannot be used (%w): get new certificates", err)
	}
	now := e.Now()
	if now.After(dist.cert.NotAfter) {
		return fmt.Errorf("the distributor certificate ran out on %s: get new certificates", dist.cert.NotAfter.Format("2 January 2006"))
	}
	if !covers(dist.cert, duids) {
		return errors.New("the distributor certificate does not name every panel in the settings: get new certificates")
	}
	files := map[string][]byte{}
	for k, v := range e.app {
		files[k] = v
	}
	if err := wgt.Configure(files, set.ServerURL); err != nil {
		return err
	}
	pkg, err := wgt.Build(files,
		wgt.Signer{Key: author.key, Chain: []*x509.Certificate{author.cert, e.AuthorCA}},
		wgt.Signer{Key: dist.key, Chain: []*x509.Certificate{dist.cert, e.DistributorCA}},
		now)
	if err != nil {
		return err
	}
	if _, err := wgt.Check(pkg); err != nil {
		return fmt.Errorf("the package did not pass its own check: %w", err)
	}
	sum := sha256.Sum256(pkg)
	rec := buildRecord{Version: e.info.Version, Size: len(pkg), SHA256: hex.EncodeToString(sum[:]), BuiltAt: now.UTC(), ServerURL: set.ServerURL, DUIDs: duids}
	recJSON, _ := json.MarshalIndent(rec, "", "  ")
	dir := e.path("package")
	if err := writeFile(filepath.Join(dir, e.wgtName()), pkg, 0o644); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(dir, "sssp_config.xml"), wgt.SSSPConfig(e.info, len(pkg)), 0o644); err != nil {
		return err
	}
	return writeFile(filepath.Join(dir, "build.json"), append(recJSON, '\n'), 0o600)
}

// PackageFile returns one of the two files the panel fetches.
func (e *Engine) PackageFile(name string) (string, error) {
	if name != "sssp_config.xml" && name != e.wgtName() {
		return "", os.ErrNotExist
	}
	p := filepath.Join(e.path("package"), name)
	if _, err := os.Stat(p); err != nil {
		return "", err
	}
	return p, nil
}

// ---- Samsung sign-in ----

// BeginSignIn opens the listener for Samsung's answer and returns the page
// to open. The session is kept in memory only and is gone when the program
// ends.
func (e *Engine) BeginSignIn() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.pending != nil {
		select {
		case <-e.pending.Done():
		default:
			return samsung.SignInURL, nil // still waiting: the same page will do
		}
	}
	p, err := e.StartSignIn(10 * time.Minute)
	if err != nil {
		return "", err
	}
	e.pending, e.signInErr = p, ""
	go func() {
		<-p.Done()
		sess, err := p.Result()
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.pending != p {
			return
		}
		e.pending = nil
		if err != nil {
			e.signInErr = err.Error()
			return
		}
		e.session = &sess
	}()
	return samsung.SignInURL, nil
}

// ForgetSignIn drops the session and ends a sign-in that is waiting.
func (e *Engine) ForgetSignIn() {
	e.mu.Lock()
	p := e.pending
	e.pending, e.session, e.signInErr = nil, nil, ""
	e.mu.Unlock()
	if p != nil {
		p.Cancel()
	}
}

// ---- the panel ----

func (e *Engine) ReadDUID(ctx context.Context, addr string) (string, error) {
	return panel.ReadDUID(ctx, e.SDB, addr)
}

// ---- the install address ----

// A Hit is one request for an install file.
type Hit struct {
	At     time.Time `json:"at"`
	File   string    `json:"file"`
	From   string    `json:"from"`
	Status int       `json:"status"`
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) { w.status = code; w.ResponseWriter.WriteHeader(code) }

// InstallHandler serves /install/sssp_config.xml and /install/<package>.wgt
// and nothing else. The panel's launcher needs a Content-Length, which
// http.ServeFile sends.
func (e *Engine) InstallHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, status: 200}
		name := strings.TrimPrefix(r.URL.Path, "/install/")
		switch {
		case r.Method != http.MethodGet && r.Method != http.MethodHead:
			http.Error(sw, "method not allowed", http.StatusMethodNotAllowed)
		case name == r.URL.Path:
			http.NotFound(sw, r)
		default:
			p, err := e.PackageFile(name)
			if err != nil {
				http.NotFound(sw, r)
				break
			}
			w.Header().Set("Cache-Control", "no-store")
			http.ServeFile(sw, r, p)
		}
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		e.mu.Lock()
		e.hits = append(e.hits, Hit{At: e.Now().UTC(), File: strings.TrimPrefix(r.URL.Path, "/"), From: host, Status: sw.status})
		if len(e.hits) > 50 {
			e.hits = e.hits[len(e.hits)-50:]
		}
		e.mu.Unlock()
	})
}

// StartInstall serves the install address on this computer's network.
func (e *Engine) StartInstall() error {
	if _, err := e.PackageFile("sssp_config.xml"); err != nil {
		return errors.New("there is no package yet: build it first")
	}
	set := e.Settings()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.install != nil && e.port == set.InstallPort {
		return nil
	}
	l, err := net.Listen("tcp", ":"+strconv.Itoa(set.InstallPort))
	if err != nil {
		return fmt.Errorf("port %d on this computer is in use. Choose another port for the install address", set.InstallPort)
	}
	if e.install != nil {
		_ = e.install.Close()
	}
	mux := http.NewServeMux()
	mux.Handle("/install/", e.InstallHandler())
	e.install, e.port = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}, set.InstallPort
	go func(srv *http.Server) { _ = srv.Serve(l) }(e.install)
	return nil
}

func (e *Engine) StopInstall() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.install != nil {
		_ = e.install.Close()
		e.install = nil
	}
}

// LANAddresses lists this computer's addresses a panel could reach.
func LANAddresses() []string {
	var private, other []string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipn.IP.To4()
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		if ip.IsPrivate() {
			private = append(private, ip.String())
		} else {
			other = append(other, ip.String())
		}
	}
	sort.Strings(private)
	sort.Strings(other)
	return append(private, other...)
}

// ---- what the page shows ----

type CertState struct {
	Present  bool      `json:"present"`
	Problem  string    `json:"problem,omitempty"`
	Name     string    `json:"name,omitempty"`
	Issuer   string    `json:"issuer,omitempty"`
	NotAfter time.Time `json:"notAfter,omitempty"`
	Expired  bool      `json:"expired"`
	DaysLeft int       `json:"daysLeft"`
	DUIDs    []string  `json:"duids,omitempty"`
	Covers   bool      `json:"covers"`
}

type State struct {
	App struct {
		Version string `json:"version"`
		Package string `json:"package"`
	} `json:"app"`
	DataDir  string   `json:"dataDir"`
	Settings Settings `json:"settings"`
	SignIn   struct {
		State string `json:"state"` // none, waiting, done, failed
		Email string `json:"email,omitempty"`
		Error string `json:"error,omitempty"`
	} `json:"signIn"`
	Author      CertState `json:"author"`
	Distributor CertState `json:"distributor"`
	Package     struct {
		Present bool `json:"present"`
		buildRecord
		Stale bool `json:"stale"`
	} `json:"package"`
	Install struct {
		Running   bool     `json:"running"`
		Port      int      `json:"port"`
		Addresses []string `json:"addresses"`
		File      string   `json:"file"`
		Hits      []Hit    `json:"hits"`
	} `json:"install"`
	SDB bool `json:"sdb"`
}

func maskEmail(s string) string {
	at := strings.LastIndex(s, "@")
	if at < 1 {
		return ""
	}
	return s[:1] + "***" + s[at:]
}

func (e *Engine) certState(kind string, duids []string) CertState {
	id, err := e.load(kind)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return CertState{}
		}
		return CertState{Problem: err.Error()}
	}
	now := e.Now()
	cs := CertState{
		Present: true, Name: id.cert.Subject.CommonName, Issuer: id.cert.Issuer.CommonName,
		NotAfter: id.cert.NotAfter, Expired: now.After(id.cert.NotAfter),
		DaysLeft: int(id.cert.NotAfter.Sub(now).Hours() / 24),
	}
	if kind == "distributor" {
		cs.DUIDs = pki.DeviceIDs(id.cert)
		cs.Covers = covers(id.cert, duids)
	}
	return cs
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// State describes everything the page shows. It holds no key and no token.
func (e *Engine) State() State {
	var st State
	st.App.Version, st.App.Package = e.info.Version, e.info.Package
	st.DataDir = e.dir
	st.Settings = e.Settings()
	st.SDB = e.SDB != ""
	st.Author = e.certState("author", nil)
	st.Distributor = e.certState("distributor", st.Settings.DUIDs)

	if data, err := os.ReadFile(filepath.Join(e.path("package"), "build.json")); err == nil {
		if json.Unmarshal(data, &st.Package.buildRecord) == nil {
			if _, err := e.PackageFile(e.wgtName()); err == nil {
				st.Package.Present = true
				st.Package.Stale = st.Package.Version != e.info.Version || st.Package.ServerURL != st.Settings.ServerURL || !sameStrings(st.Package.DUIDs, st.Settings.DUIDs)
			}
		}
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case e.session != nil:
		st.SignIn.State, st.SignIn.Email = "done", maskEmail(e.session.Email)
	case e.pending != nil:
		st.SignIn.State = "waiting"
	case e.signInErr != "":
		st.SignIn.State, st.SignIn.Error = "failed", e.signInErr
	default:
		st.SignIn.State = "none"
	}
	st.Install.Running = e.install != nil
	st.Install.Port = st.Settings.InstallPort
	if e.install != nil {
		st.Install.Port = e.port
	}
	st.Install.File = e.wgtName()
	for _, ip := range LANAddresses() {
		st.Install.Addresses = append(st.Install.Addresses, fmt.Sprintf("http://%s:%d/install", ip, st.Install.Port))
	}
	if st.Install.Addresses == nil {
		st.Install.Addresses = []string{}
	}
	st.Install.Hits = append([]Hit{}, e.hits...)
	return st
}
