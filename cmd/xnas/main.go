// Command xnas is the single binary behind every xNas service.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/kodekit/xnas/internal/core"
	"github.com/kodekit/xnas/internal/gateway"
)

const usage = `Usage: xnas <command>

  setup-code             show the code needed to create the first administrator
  reset-password <name>  set a new administrator password (reads it from standard input)
  version                show the version

Used by systemd:
  core                   privileged service on a local socket
  web                    HTTPS service (runs without privileges)
  run <job>              start a scheduled job
`

func main() {
	log.SetFlags(0) // the journal adds timestamps
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := dispatch(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "xnas:", err)
		os.Exit(1)
	}
}

func dispatch(ctx context.Context, a []string) error {
	if len(a) == 0 {
		fmt.Print(usage)
		return nil
	}
	switch {
	case a[0] == "core" && len(a) == 1:
		return core.Run(ctx)
	case a[0] == "web" && len(a) == 1:
		if os.Geteuid() == 0 {
			return errors.New("the web service must not run as root")
		}
		listen := os.Getenv("XNAS_LISTEN")
		if listen == "" {
			listen = ":8443"
		}
		return gateway.Run(ctx, listen, core.SocketPath)
	case a[0] == "run" && len(a) == 2:
		return local("/local/run/"+url.PathEscape(a[1]), nil)
	case a[0] == "setup-code" && len(a) == 1:
		b, err := os.ReadFile("/var/lib/xnas/setup-code")
		if os.IsNotExist(err) {
			return errors.New("setup is already complete, or the service has not started yet")
		}
		if err != nil {
			return errors.New("run this command as root")
		}
		fmt.Print(string(b))
		return nil
	case a[0] == "reset-password" && len(a) == 2:
		fmt.Fprint(os.Stderr, "New password (visible while typing): ")
		pw, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && err != io.EOF {
			return err
		}
		if err := local("/local/password", map[string]string{"name": a[1], "password": strings.TrimRight(pw, "\r\n")}); err != nil {
			return err
		}
		fmt.Println("Password changed. Existing sessions were signed out.")
		return nil
	case a[0] == "version":
		fmt.Println(core.Version)
		return nil
	}
	fmt.Print(usage)
	return errors.New("unknown command")
}

func local(path string, body any) error {
	b, _ := json.Marshal(body)
	hc := &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", core.SocketPath)
	}}}
	res, err := hc.Post("http://core"+path, "application/json", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		var e struct{ Error string }
		json.NewDecoder(res.Body).Decode(&e)
		return errors.New(e.Error)
	}
	return nil
}
