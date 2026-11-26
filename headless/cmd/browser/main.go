package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/niklasfasching/x/headless"
)

var sock = flag.String("s", filepath.Join(os.TempDir(), "headless.sock"), "browser socket path")
var browserArgs []string

func main() {
	log.SetFlags(0)
	flag.Func("a", "browser arg", func(s string) error {
		browserArgs = append(browserArgs, s)
		return nil
	})
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		log.Fatal("usage: browser [-s sock] <open|cmd> [args...]")
	} else if args[0] == "daemon" {
		daemon()
		return
	} else if args[0] == "open" {
		if len(args) != 2 {
			log.Fatal("usage: browser open <url>")
		} else if err := ensureDaemon(); err != nil {
			log.Fatal(err)
		}
	}
	if out, err := headless.BrowserClient(context.Background(), *sock, args...); out != "" {
		log.Println(out)
	} else if err != nil {
		log.Fatal(err)
	}
}

func daemon() {
	args := map[string]any{}
	for _, s := range browserArgs {
		k, v, _ := strings.Cut(s, "=")
		args[k] = cmp.Or(v, "true")
	}
	b := &headless.Browser{Args: args}
	defer func() {
		if b.Session != nil {
			_ = b.Close()
		}
	}()
	if err := b.Listen(context.Background(), *sock, time.Minute); err != nil {
		log.Fatal(err)
	}
}

func ensureDaemon() error {
	if _, err := headless.BrowserClient(context.Background(), *sock, "eval", "null"); err == nil {
		return nil
	}
	_ = os.Remove(*sock)
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{"-s", *sock}
	for _, a := range browserArgs {
		args = append(args, "-a", a)
	}
	cmd := exec.Command(exe, append(args, "daemon")...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	for range 100 {
		if _, err := os.Stat(*sock); err == nil {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("daemon did not create %s", filepath.Clean(*sock))
}
