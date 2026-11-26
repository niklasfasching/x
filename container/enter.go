package container

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"time"
)

const SandboxTag = "sandbox"

type Sandbox struct {
	sock   string
	cancel context.CancelFunc
	done   chan error
}

func (img *Image) Sandbox(ctx context.Context, spec Spec) (*Sandbox, error) {
	spec.Proxy = cmp.Or(spec.Proxy, img.Proxy)
	sock := fmt.Sprintf("/tmp/sandbox-%d.sock", time.Now().UnixNano())
	l, err := net.Listen("unix", sock)
	if err != nil {
		return nil, err
	}
	ul := l.(*net.UnixListener)
	ul.SetUnlinkOnClose(false)
	f, err := ul.File()
	l.Close()
	if err != nil {
		os.Remove(sock)
		return nil, err
	}
	spec.ExtraFiles = append(spec.ExtraFiles, f)
	job := img.File.Job(img.LayersDir, "", "", nil, "", SandboxTag)
	ctx, cancel := context.WithCancel(ctx)
	s := &Sandbox{sock: sock, cancel: cancel, done: make(chan error, 1)}
	go func() {
		defer f.Close()
		defer os.Remove(sock)
		s.done <- Run(ctx, job, spec)
	}()
	return s, nil
}

func (s *Sandbox) Exec(argv ...string) (stdout, stderr string, exitCode int, err error) {
	if len(argv) == 0 {
		return "", "", -1, fmt.Errorf("sandbox: empty argv")
	}
	return Enter(s.sock, Job{Path: argv[0], Args: argv[1:]})
}

func (s *Sandbox) Close() error {
	s.cancel()
	return <-s.done
}

type Funcs map[string]func(Job) error

func (fs Funcs) Dispatch(j Job) error {
	if j.Path != "" {
		return RunJob(j)
	} else if len(j.Args) == 0 {
		return fmt.Errorf("dispatch: empty args")
	} else if h, ok := fs[j.Args[0]]; ok {
		return h(j)
	}
	return fmt.Errorf("dispatch: unknown func %q", j.Args[0])
}

func SandboxFunc(j Job) error {
	l, err := net.FileListener(os.NewFile(3, "ctrl"))
	if err != nil {
		return fmt.Errorf("sandbox: inherit listener: %w", err)
	}
	defer l.Close()
	return RunFunc(j.Chroot, j.SockPath, ServeEnter(l))
}

func ServeEnter(l net.Listener) func(string) error {
	return func(proxyAddr string) error {
		for {
			conn, err := l.Accept()
			if errors.Is(err, net.ErrClosed) {
				return nil
			} else if err != nil {
				return err
			}
			go handleEnter(conn, proxyAddr)
		}
	}
}

func handleEnter(conn net.Conn, proxyAddr string) {
	defer conn.Close()
	job, res := Job{}, struct {
		Stdout, Stderr, Err string
		ExitCode            int
	}{ExitCode: -1}
	defer func() { json.NewEncoder(conn).Encode(res) }()
	if err := json.NewDecoder(conn).Decode(&job); err != nil {
		res.Err = err.Error()
		return
	}
	cmd, err := job.Cmd(proxyAddr)
	if err != nil {
		res.Err = err.Error()
		return
	}
	stdout, stderr := bytes.Buffer{}, bytes.Buffer{}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	res.Stdout, res.Stderr = stdout.String(), stderr.String()
	if cmd.ProcessState != nil {
		res.ExitCode = cmd.ProcessState.ExitCode()
	} else if err != nil {
		res.Err = err.Error()
	}
}

func Enter(ctrlSock string, job Job) (stdout, stderr string, exitCode int, err error) {
	conn, err := net.Dial("unix", ctrlSock)
	if err != nil {
		return "", "", -1, err
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(job); err != nil {
		return "", "", -1, err
	}
	res := struct {
		Stdout, Stderr, Err string
		ExitCode            int
	}{}
	if err := json.NewDecoder(conn).Decode(&res); err != nil {
		return "", "", -1, err
	} else if res.Err != "" {
		return res.Stdout, res.Stderr, res.ExitCode, errors.New(res.Err)
	}
	return res.Stdout, res.Stderr, res.ExitCode, nil
}
