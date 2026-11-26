package container

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

type Chroot struct {
	LowerDir, UpperDir, WorkDir string
	BindPaths                   []string
}

type Spec struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Proxy          http.Handler
	Binds          []string
	ExtraFiles     []*os.File
	CloneFlags     uintptr
	UseSubIDMap    bool
}

type Job struct {
	Chroot
	Path, SockPath string
	Args, Env      []string
	Dir            string
	Limits         map[int]uint64 // unix.RLIMIT_*
}

var EnvKey = "RE_EXEC_NAMESPACED"
var Exe = func() string {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	return exe
}()
var ChrootSockPath = "/run/proxy.sock"

func Run(ctx context.Context, j Job, p Spec) error {
	j.Chroot.BindPaths = append(j.Chroot.BindPaths, p.Binds...)
	if j.Chroot.UpperDir == "" {
		d, err := os.MkdirTemp("", "container-upper-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(d)
		j.Chroot.UpperDir = d
	}
	if j.Chroot.WorkDir == "" {
		d, err := os.MkdirTemp("", "container-work-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(d)
		j.Chroot.WorkDir = d
	}
	if p.Proxy != nil {
		p.CloneFlags |= syscall.CLONE_NEWNET
		j.SockPath = cmp.Or(j.SockPath, filepath.Join(j.Chroot.UpperDir, "proxy.sock"))
		j.Chroot.BindPaths = append(j.Chroot.BindPaths, j.SockPath+":"+ChrootSockPath+":rw")
	}
	if j.SockPath != "" {
		if err := ServeUnix(ctx, j.SockPath, p.Proxy); err != nil {
			return err
		}
	}
	bs, err := json.Marshal(j)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, Exe)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = j.Env, p.Stdin, p.Stdout, p.Stderr
	cmd.ExtraFiles = p.ExtraFiles
	return ExecNamespaced(cmd, string(bs), p.CloneFlags, p.UseSubIDMap)
}

func RunFunc(chroot Chroot, hostSockPath string, f func(proxyAddr string) error) error {
	if hostSockPath != "" {
		if err := LoopbackUp(); err != nil {
			return fmt.Errorf("job: %w", err)
		}
	}
	return chroot.Apply(func() error {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		proxyAddr := ""
		if hostSockPath != "" {
			proxyAddr = "127.0.0.1:8000"
			if err := Tunnel(ctx, proxyAddr, ChrootSockPath); err != nil {
				return fmt.Errorf("job: tunnel: %w", err)
			}
		}
		return f(proxyAddr)
	})
}

func RunJob(job Job) error {
	return RunFunc(job.Chroot, job.SockPath, func(proxyAddr string) error {
		cmd, err := job.Cmd(proxyAddr)
		if err != nil {
			return err
		}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	})
}

func (j *Job) Cmd(proxyAddr string) (*exec.Cmd, error) {
	if j.Dir != "" {
		if err := os.MkdirAll(j.Dir, 0755); err != nil {
			return nil, fmt.Errorf("job: mkdir dir: %w", err)
		}
	}
	cmd := exec.Command(j.Path, j.Args...)
	cmd.Dir, cmd.Env = j.Dir, j.Env
	if proxyAddr != "" {
		cmd.Env = append(cmd.Env,
			"http_proxy=http://"+proxyAddr,
			"https_proxy=http://"+proxyAddr,
		)
	}
	return cmd, nil
}

func Dispatch(f func(Job) error) {
	if v, j := os.Getenv(EnvKey), (Job{}); v == "" {
		return
	} else if err := AwaitIDMapping(); err != nil {
		log.Fatal(err)
	} else if err := json.Unmarshal([]byte(v), &j); err != nil {
		log.Fatal(fmt.Errorf("job: parse: %w", err))
	} else {
		for r, val := range j.Limits {
			unix.Setrlimit(r, &unix.Rlimit{Cur: val, Max: val})
		}
		if err := f(j); err != nil {
			log.Fatal(err)
		}
	}
	os.Exit(0)
}

func (c Chroot) Apply(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errors.Join(err, r.(error))
		}
	}()
	chrootDir := mkdir(c.WorkDir, "chroot")
	if c.LowerDir != "" {
		overlay(c.LowerDir, chrootDir, c.UpperDir, mkdir(c.WorkDir, "work"))
	}
	mount("tmpfs", mkdir(chrootDir, "dev"), "tmpfs", 0, "mode=755")
	for _, s := range []string{"null", "zero", "urandom"} {
		mount("/dev/"+s, touch(0644, chrootDir, "dev", s), "", syscall.MS_BIND, "")
	}
	mount("tmpfs", mkdir(chrootDir, "dev", "shm"), "tmpfs", 0, "mode=1777")
	mount("/proc", mkdir(chrootDir, "proc"), "proc", 0, "")
	mount("/tmp", mkdir(chrootDir, "tmp"), "tmpfs", 0, "")
	for _, srcPath := range c.BindPaths {
		xs := strings.SplitN(srcPath+"::", ":", 3)
		srcPath, dstPath := xs[0], filepath.Join(chrootDir, cmp.Or(xs[1], srcPath))
		flags := uintptr(syscall.MS_BIND | syscall.MS_REC)
		if kind := cmp.Or(xs[2], "ro"); kind == "ro" {
			flags = flags | syscall.MS_RDONLY
		}
		if f, err := os.Stat(srcPath); err != nil {
			panic(fmt.Errorf("failed to stat bind path %q: %w", srcPath, err))
		} else if f.IsDir() {
			mkdir(dstPath)
		} else {
			touch(0644, dstPath)
		}
		mount(srcPath, dstPath, "", flags, "")
	}
	try(syscall.Mount(chrootDir, chrootDir, "", syscall.MS_BIND|syscall.MS_REC, ""), "")
	try(unix.PivotRoot(chrootDir, mkdir(chrootDir, ".old")), "")
	try(syscall.Unmount("/.old", syscall.MNT_DETACH), "")
	try(syscall.Chdir("/"), "")
	return f()
}

func ExecNamespaced(cmd *exec.Cmd, v string, clone uintptr, useSubIDMap bool) error {
	allCaps := []uintptr{} // could also use DAC_OVERRIDE|SYS_ADMIN|SYS_CHROOT
	for i := 0; i <= unix.CAP_LAST_CAP; i++ {
		allCaps = append(allCaps, uintptr(i))
	}
	uid, gid := os.Getuid(), os.Getgid()
	cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", EnvKey, v))
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  clone | syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWPID,
		AmbientCaps: allCaps,
	}
	// https://github.com/golang/go/issues/50098
	if !useSubIDMap || uid == 0 {
		size := 1
		if uid == 0 {
			size = 65536
		}
		cmd.SysProcAttr.GidMappingsEnableSetgroups = uid == 0
		cmd.SysProcAttr.UidMappings = []syscall.SysProcIDMap{{HostID: uid, Size: size}}
		cmd.SysProcAttr.GidMappings = []syscall.SysProcIDMap{{HostID: gid, Size: size}}
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start child: %v", err)
	}
	defer cmd.Process.Kill()
	if useSubIDMap && uid != 0 {
		pid, uid, gid := fmt.Sprint(cmd.Process.Pid), fmt.Sprint(uid), fmt.Sprint(gid)
		uidMappings := []string{pid, "0", uid, "1", "1", "100000", "65536"}
		gidMappings := []string{pid, "0", gid, "1", "1", "100000", "65536"}
		if err := exec.Command("newuidmap", uidMappings...).Run(); err != nil {
			return fmt.Errorf("failed to run newuidmap: %w", err)
		} else if err := exec.Command("newgidmap", gidMappings...).Run(); err != nil {
			return fmt.Errorf("failed to run newgidmap: %w", err)
		} else if err := cmd.Process.Signal(syscall.SIGUSR1); err != nil {
			return fmt.Errorf("failed to signal: %w", err)
		}
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("failed to exec in namespace: %w", err)
	}
	return nil
}

func AwaitIDMapping() error {
	if os.Getuid() != 0 || os.Getgid() != 0 {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGUSR1)
		<-ch
		signal.Stop(ch)
		close(ch)
		if uid, gid := os.Getuid(), os.Getgid(); uid != 0 || gid != 0 {
			return fmt.Errorf("uid / gid mapping failed: uid=%d gid=%d", uid, gid)
		}
	}
	return nil
}
