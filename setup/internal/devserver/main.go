// devserver runs the setup page against a stand-in for Samsung, so that the
// page can be worked on without a Samsung account or a panel. The sign-in
// completes by itself after two seconds and the certificates are worthless.
//
//	go run ./setup/internal/devserver
package main

import (
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	em32dx "github.com/avandeputte/tesserae.em32dx"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/engine"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/fake"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/samsung"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/web"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8791", "where the page listens")
	dir := flag.String("data", "", "data folder (a temporary one when empty)")
	refuse := flag.String("refuse", "", "make the stand-in refuse every certificate with this text")
	fail := flag.Bool("fail-signin", false, "make the sign-in fail")
	token := flag.Bool("print-token", false, "print the page's token (for scripted checks)")
	flag.Parse()
	if *dir == "" {
		d, err := os.MkdirTemp("", "em32dx-setup-dev")
		if err != nil {
			panic(err)
		}
		*dir = d
	}
	eng, err := engine.New(*dir, em32dx.AppFS, "app")
	if err != nil {
		panic(err)
	}
	fs := fake.NewSamsung()
	fs.Delay = time.Second
	if *refuse != "" {
		fs.Refuse = &samsung.Error{Status: 400, Message: *refuse}
	}
	eng.Issuer, eng.AuthorCA, eng.DistributorCA = fs, fs.Author.Cert, fs.Partner.Cert
	eng.StartSignIn = func(time.Duration) (engine.PendingSignIn, error) {
		s := fake.NewSignIn()
		go func() {
			time.Sleep(2 * time.Second)
			if *fail {
				s.Finish(samsung.Session{}, fmt.Errorf("no sign-in arrived in time"))
				return
			}
			s.Finish(samsung.Session{AccessToken: "dev", UserID: "dev", Email: "dana@example.com"}, nil)
		}()
		return s, nil
	}
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		panic(err)
	}
	srv := web.New(eng, "dev")
	fmt.Printf("stand-in setup page at http://%s/ (data in %s)\n", l.Addr(), *dir)
	if *token {
		fmt.Println("token", srv.Token())
	}
	panic(http.Serve(l, srv.Handler()))
}
