// em32dx-setup builds the Tesserae app for a Samsung EM32DX panel, signs it
// with certificates Samsung issues to the person's own account, and serves
// it to the panel. It opens a page in the browser and listens on this
// computer only, apart from the install address the panel fetches from.
//
//	go run ./setup
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	em32dx "github.com/avandeputte/tesserae.em32dx"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/engine"
	"github.com/avandeputte/tesserae.em32dx/setup/internal/web"
)

// version is set when a release is built.
var version = "dev"

func defaultDir() string {
	base, err := os.UserConfigDir()
	if err != nil {
		base = "."
	}
	return filepath.Join(base, "tesserae-em32dx-setup")
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

func main() {
	dir := flag.String("data", defaultDir(), "folder for your keys, certificates and the built app")
	port := flag.Int("port", 8791, "port for the page on this computer (another one is used if it is taken)")
	noBrowser := flag.Bool("no-browser", false, "do not open the page, only print its address")
	showVersion := flag.Bool("version", false, "print the version and stop")
	flag.Parse()

	eng, err := engine.New(*dir, em32dx.AppFS, "app")
	if err != nil {
		fmt.Fprintln(os.Stderr, "em32dx-setup:", err)
		os.Exit(1)
	}
	if *showVersion {
		fmt.Printf("em32dx-setup %s (panel app %s)\n", version, eng.Info().Version)
		return
	}

	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(*port))
	if err != nil {
		if l, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			fmt.Fprintln(os.Stderr, "em32dx-setup:", err)
			os.Exit(1)
		}
	}
	url := "http://" + l.Addr().String() + "/"
	srv := &http.Server{Handler: web.New(eng, version).Handler(), ReadHeaderTimeout: 10 * time.Second}

	fmt.Printf("Tesserae for the EM32DX, setup %s (panel app %s)\n\n", version, eng.Info().Version)
	fmt.Printf("  The page:   %s\n", url)
	fmt.Printf("  Your files: %s\n\n", eng.Dir())
	fmt.Println("Leave this window open while you use the page. Press Ctrl+C to stop.")
	if !*noBrowser {
		openBrowser(url)
	}

	done := make(chan os.Signal, 1)
	signal.Notify(done, os.Interrupt)
	go func() {
		<-done
		eng.StopInstall()
		eng.ForgetSignIn()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()
	if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(os.Stderr, "em32dx-setup:", err)
		os.Exit(1)
	}
}
