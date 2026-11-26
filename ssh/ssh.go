package ssh

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/sync/errgroup"
)

type Client struct{ *ssh.Client }

type readCloser struct {
	io.Reader
	close func() error
}

func DialAgent(user, host string) (*Client, error) {
	socket, err := net.Dial("unix", os.Getenv("SSH_AUTH_SOCK"))
	if err != nil {
		return nil, err
	}
	signers, err := agent.NewClient(socket).Signers()
	if err != nil {
		return nil, err
	}
	hostKey, err := knownhosts.New(os.ExpandEnv("$HOME/.ssh/known_hosts"))
	if err != nil {
		return nil, err
	}
	cfg := &ssh.ClientConfig{
		User:            user,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signers...)},
		HostKeyCallback: hostKey,
	}
	cfg.SetDefaults()
	return dial(host, cfg)
}

func DialKey(user, host string, key, hostKey []byte) (*Client, error) {
	signer, err := ssh.ParsePrivateKey([]byte(strings.ReplaceAll(string(key), `\n`, "\n")))
	if err != nil {
		return nil, fmt.Errorf("parse ssh key: %w", err)
	}
	expectedHostKey, _, _, _, err := ssh.ParseAuthorizedKey(hostKey)
	if err != nil {
		return nil, fmt.Errorf("parse host key: %w", err)
	}
	return dial(host, &ssh.ClientConfig{
		User:              user,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback:   ssh.FixedHostKey(expectedHostKey),
		HostKeyAlgorithms: []string{expectedHostKey.Type()},
	})
}

func dial(host string, cfg *ssh.ClientConfig) (*Client, error) {
	c, err := ssh.Dial("tcp", host+":22", cfg)
	if err != nil {
		return nil, fmt.Errorf("ssh dial: %w", err)
	}
	return &Client{c}, nil
}

func (c *Client) Exec(cmd string, env ...string) (io.WriteCloser, io.ReadCloser, error) {
	session, err := c.NewSession()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create session: %w", err)
	} else if len(env)%2 != 0 {
		return nil, nil, fmt.Errorf("env kv pairs mismatched: %v", env)
	}
	for i := 0; i+1 < len(env); i += 2 {
		session.Setenv(env[i], env[i+1])
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to open stdin: %w", err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to open stdout: %w", err)
	} else if err := session.Start(cmd); err != nil {
		return nil, nil, fmt.Errorf("failed to start session: %w", err)
	}
	return stdin, &readCloser{stdout, session.Close}, nil
}

func (c *Client) Run(script string, capture bool, env ...string) (string, error) {
	preamble := "set -euo pipefail;\n"
	for i := 0; i < len(env); i += 2 {
		preamble += fmt.Sprintf("%s=\"%s\"\n", env[i], env[i+1])
	}
	s, err := c.NewSession()
	if err != nil {
		return "", err
	}
	if capture {
		bs, err := s.CombinedOutput(preamble + script)
		return strings.TrimSpace(string(bs)), err
	}
	s.Stdin, s.Stdout, s.Stderr = os.Stdin, os.Stdout, os.Stderr
	return "", s.Run(preamble + script)
}

func (c *Client) Copy(localPath, remotePath string) error {
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	s, err := c.NewSession()
	if err != nil {
		return err
	}
	g := errgroup.Group{}
	g.Go(func() error {
		w, err := s.StdinPipe()
		if err != nil {
			return err
		}
		defer w.Close()
		// since scp does not allow writing to busy files we'll scp + mv
		fmt.Fprintf(w, "C%#o %d %s\n", fi.Mode(), fi.Size(), filepath.Base(remotePath)+".tmp")
		_, err = io.Copy(w, f)
		fmt.Fprint(w, "\x00")
		return err
	})
	g.Go(func() error {
		return s.Run(fmt.Sprintf(`mkdir -p '%[1]s' && scp -t '%[1]s' && mv '%[2]s.tmp' '%[2]s'`,
			filepath.Dir(remotePath), remotePath))
	})
	return g.Wait()
}

func (r *readCloser) Close() error { return r.close() }
