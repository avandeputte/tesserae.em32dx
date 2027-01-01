// Package web is the setup program's page and the small API behind it. It
// listens on this computer only.
package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/avandeputte/tesserae.em32dx/setup/internal/engine"
)

//go:embed static/index.html static/app.js static/app.css
var static embed.FS

type Server struct {
	Engine  *engine.Engine
	Version string
	token   string
}

func New(e *engine.Engine, version string) *Server {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return &Server{Engine: e, Version: version, token: hex.EncodeToString(b)}
}

// Token is what the page sends with every request. Tests use it.
func (s *Server) Token() string { return s.token }

// local reports whether the request names this computer. A page on another
// site that points a name at 127.0.0.1 fails here.
func local(r *http.Request) bool {
	host := r.Host
	if h, _, err := net.SplitHostPort(r.Host); err == nil {
		host = h
	}
	return host == "127.0.0.1" || host == "localhost" || host == "[::1]" || host == "::1"
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.page)
	mux.HandleFunc("/api/", s.api)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		if !local(r) {
			http.Error(w, "this page is for this computer only", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name, ctype := "", ""
	switch r.URL.Path {
	case "/":
		name, ctype = "static/index.html", "text/html; charset=utf-8"
	case "/app.js":
		name, ctype = "static/app.js", "text/javascript; charset=utf-8"
	case "/app.css":
		name, ctype = "static/app.css", "text/css; charset=utf-8"
	default:
		http.NotFound(w, r)
		return
	}
	data, err := static.ReadFile(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if name == "static/index.html" {
		data = []byte(strings.NewReplacer("{{TOKEN}}", s.token, "{{VERSION}}", s.Version).Replace(string(data)))
	}
	w.Header().Set("Content-Type", ctype)
	_, _ = w.Write(data)
}

type reply struct {
	Error string        `json:"error,omitempty"`
	State *engine.State `json:"state,omitempty"`
	URL   string        `json:"url,omitempty"`
	DUID  string        `json:"duid,omitempty"`
}

func (s *Server) send(w http.ResponseWriter, status int, rep reply) {
	st := s.Engine.State()
	rep.State = &st
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(rep)
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	s.send(w, http.StatusUnprocessableEntity, reply{Error: err.Error()})
}

func (s *Server) api(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Setup-Token")), []byte(s.token)) != 1 {
		http.Error(w, "open the page from the address the program printed", http.StatusForbidden)
		return
	}
	route := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/")
	var body struct {
		ServerURL   string   `json:"serverUrl"`
		DUIDs       []string `json:"duids"`
		InstallPort int      `json:"installPort"`
		Address     string   `json:"address"`
	}
	if r.Method == http.MethodPost {
		data, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		if err == nil && len(data) > 0 {
			if err := json.Unmarshal(data, &body); err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
		}
	}
	e := s.Engine
	switch route {
	case "GET state":
		s.send(w, http.StatusOK, reply{})
	case "POST settings":
		set := e.Settings()
		set.ServerURL, set.DUIDs = body.ServerURL, body.DUIDs
		if body.InstallPort != 0 {
			set.InstallPort = body.InstallPort
		}
		if _, err := e.SaveSettings(set); err != nil {
			s.fail(w, err)
			return
		}
		s.send(w, http.StatusOK, reply{})
	case "POST duid":
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		duid, err := e.ReadDUID(ctx, body.Address)
		if err != nil {
			s.fail(w, err)
			return
		}
		s.send(w, http.StatusOK, reply{DUID: duid})
	case "POST signin":
		url, err := e.BeginSignIn()
		if err != nil {
			s.fail(w, err)
			return
		}
		s.send(w, http.StatusOK, reply{URL: url})
	case "POST signout":
		e.ForgetSignIn()
		s.send(w, http.StatusOK, reply{})
	case "POST certificates":
		if err := e.Certificates(); err != nil {
			s.fail(w, err)
			return
		}
		s.send(w, http.StatusOK, reply{})
	case "POST build":
		if err := e.Build(); err != nil {
			s.fail(w, err)
			return
		}
		s.send(w, http.StatusOK, reply{})
	case "POST install/start":
		if err := e.StartInstall(); err != nil {
			s.fail(w, err)
			return
		}
		s.send(w, http.StatusOK, reply{})
	case "POST install/stop":
		e.StopInstall()
		s.send(w, http.StatusOK, reply{})
	case "GET file/sssp_config.xml", "GET file/package":
		name := "sssp_config.xml"
		if route == "GET file/package" {
			name = e.Info().Package + ".wgt"
		}
		p, err := e.PackageFile(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		http.ServeFile(w, r, p)
	default:
		http.NotFound(w, r)
	}
}
