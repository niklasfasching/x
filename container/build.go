package container

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"slices"
)

type Builder struct {
	Registry
	LayersDir   string
	Force       bool
	Env, Mounts []string
	Proxy       http.Handler
	UseSubIDMap bool
}

type Image struct {
	LayersDir string
	Proxy     http.Handler
	*File
}

type File struct {
	BaseID, Base, CtxDir string
	CMD                  CMD
	Layers               []CMD
	Exposes              []string
	Labels               []string
}

type Recipe string

type CMD struct {
	ID, K, V    string
	WorkDir     string
	Env, Mounts []string
}

var LayerInfoFile = ".layer.txt"

func (b *Builder) Build(ctx context.Context, f *File, ctxDir string,
	stdout, stderr io.Writer) (img *Image, err error) {
	ctxDir = cmp.Or(ctxDir, f.CtxDir)
	defer func() {
		if r := recover(); r != nil {
			err = errors.Join(err, r.(error))
		}
	}()
	baseDir := filepath.Join(b.LayersDir, f.BaseID)
	changed, err := b.Registry.Pull(f.Base, baseDir, b.Force)
	if err != nil {
		return nil, fmt.Errorf("pull: %w", err)
	}
	lowerDirs, changed := []string{baseDir}, changed || b.Force
	for _, c := range f.Layers {
		layerDir := filepath.Join(b.LayersDir, c.ID)
		try(os.MkdirAll(layerDir, 0755), "mkdir layerDir")
		switch c.K {
		case "COPY":
			changed = b.Copy(c, ctxDir, layerDir) || changed
		case "RUN":
			changed = b.run(ctx, c, layerDir, lowerDirs, changed, stdout, stderr) || changed
		default:
			return nil, fmt.Errorf("unsupported cmd: %v", c)
		}
		b.FinalizeSysExtDir(layerDir)
		lowerDirs = append([]string{layerDir}, lowerDirs...)
	}
	return &Image{b.LayersDir, b.Proxy, f}, nil
}

func (b *Builder) run(ctx context.Context, c CMD, layerDir string,
	lowerDirs []string, changed bool, stdout, stderr io.Writer) bool {
	lowerDir, workDir := strings.Join(lowerDirs, ":"), layerDir+".tmp"
	layerInfoFile := filepath.Join(layerDir, LayerInfoFile)
	lowerDirBS, _ := os.ReadFile(layerInfoFile)
	// NOTE: We abuse volume as a bind mount and must rebuild any command
	// with (non-builder-lvl) bind mounts since we can't tell what changed
	if lowerDir == string(lowerDirBS) && !changed && len(c.Mounts) == 0 {
		return false
	}
	log.Printf("build RUN %s [%s]", c.V, c.ID)
	try(os.RemoveAll(layerDir), "rm layer dir")
	try(errors.Join(os.MkdirAll(layerDir, 0755), os.MkdirAll(workDir, 0755)), "mkdir layer/work dir")
	job := Job{
		Chroot: Chroot{
			LowerDir:  lowerDir,
			UpperDir:  layerDir,
			WorkDir:   workDir,
			BindPaths: append(append(slices.Clone(b.Mounts), c.Mounts...), "/etc/resolv.conf"),
		},
		Path: "sh", Args: []string{"-c", c.V},
		Dir: c.WorkDir,
		Env: slices.Concat([]string{
			"PATH=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
			"HOME=/root",
		}, b.Env, c.Env),
	}
	spec := Spec{
		Stdout:      cmp.Or(stdout, io.Writer(os.Stdout)),
		Stderr:      cmp.Or(stderr, io.Writer(os.Stderr)),
		UseSubIDMap: b.UseSubIDMap,
		Proxy:       b.Proxy,
	}
	if err := Run(ctx, job, spec); err != nil {
		panic(fmt.Errorf("run: %w", err))
	}
	try(removeOverlayDir(workDir), "rm work dir")
	try(os.WriteFile(layerInfoFile, []byte(lowerDir), 0644), "write layerInfo")
	return true
}

func (b *Builder) Copy(c CMD, contextDir, layerDir string) bool {
	ps := strings.Fields(c.V)
	if len(ps) < 2 {
		panic(fmt.Errorf("invalid COPY: %q", c.V))
	}
	srcs, dst := ps[:len(ps)-1], ps[len(ps)-1]
	dstDir := filepath.Clean(filepath.Join(layerDir, c.WorkDir, dst))
	hash := copyHash(c, contextDir)
	layerHash, _ := os.ReadFile(filepath.Join(layerDir, LayerInfoFile))
	if hash == string(layerHash) {
		return false
	}
	log.Printf("build COPY %s [%s]", c.V, c.ID)
	// TODO: broken, does not handle absolute paths / copy from bind
	try(errors.Join(os.RemoveAll(dstDir), os.MkdirAll(dstDir, 0755)), "rm/mkdir dstDir")
	for _, src := range srcs {
		srcPath := filepath.Join(contextDir, src)
		dstPath := filepath.Join(dstDir, filepath.Base(srcPath))
		if info, err := os.Stat(srcPath); err != nil {
			panic(err)
		} else if info.IsDir() {
			try(os.CopyFS(dstPath, os.DirFS(srcPath)), "copy dir %q", srcPath)
		} else {
			copyFile(srcPath, dstPath)
		}
	}
	try(os.WriteFile(filepath.Join(layerDir, LayerInfoFile), []byte(hash), 0644), "write layerInfo")
	return true
}

func (b *Builder) FinalizeSysExtDir(layerDir string) {
	name := filepath.Base(layerDir)
	extDir := filepath.Join(layerDir, "usr", "lib", "extension-release.d")
	extFile := filepath.Join(extDir, "extension-release."+name)
	try(os.MkdirAll(extDir, 0755), "mkdir extDir")
	try(os.WriteFile(extFile, []byte("ID=_any"), 0644), "write extFile")
}

func (b *Builder) Prune(excludedDockerfiles [][2]string) error {
	fs := []*File{}
	for _, x := range excludedDockerfiles {
		f, err := Parse(x[0], x[1])
		if err != nil {
			return err
		}
		fs = append(fs, f)
	}
	return b.PruneFiles(fs...)
}

func (b *Builder) PruneFiles(files ...*File) error {
	ls, ids := map[string]bool{}, []string{}
	for _, f := range files {
		maps.Copy(ls, f.LayerIDs())
	}
	fs, err := os.ReadDir(b.LayersDir)
	if err != nil {
		return err
	}
	for _, f := range fs {
		if ls[f.Name()] {
			continue
		}
		ids = append(ids, f.Name())
	}
	return b.RemoveLayers(ids...)
}

func (b *Builder) RemoveLayers(ids ...string) error {
	for _, id := range ids {
		if err := removeOverlayDir(filepath.Join(b.LayersDir, id)); err != nil {
			return err
		}
	}
	return nil
}

func removeOverlayDir(dir string) error {
	if err := os.Chmod(filepath.Join(dir, "work", "work"), 0700); err != nil &&
		!errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.RemoveAll(dir)
}

func (c CMD) Argv() (vs []string) {
	if v := cmp.Or(strings.TrimSpace(c.V), "[]"); strings.HasPrefix(v, "[") {
		if err := json.Unmarshal([]byte(v), &vs); err == nil {
			return vs
		}
	}
	return []string{c.V}
}

func (img *Image) Run(ctx context.Context, spec Spec, argv ...string) error {
	spec.Proxy = cmp.Or(spec.Proxy, img.Proxy)
	return Run(ctx, img.File.Job(img.LayersDir, "", "", nil, argv...), spec)
}

func (f *File) LayerIDs() map[string]bool {
	m := map[string]bool{f.BaseID: true}
	for _, c := range f.Layers {
		m[c.ID] = true
	}
	return m
}

func (f *File) Job(layersDir, workDir, upperDir string, limits map[int]uint64, args ...string) Job {
	c := f.CMD
	return Job{
		Chroot: Chroot{
			LowerDir:  f.LowerDir(layersDir),
			UpperDir:  upperDir,
			WorkDir:   workDir,
			BindPaths: c.Mounts,
		},
		Path:   args[0],
		Args:   args[1:],
		Env:    append([]string{"PATH=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"}, c.Env...),
		Dir:    cmp.Or(c.WorkDir, "/"),
		Limits: limits,
	}
}

func (f *File) LowerDir(layersDir string) string {
	lowerDir := filepath.Join(layersDir, f.BaseID)
	for _, l := range f.Layers {
		lowerDir = filepath.Join(layersDir, l.ID) + ":" + lowerDir
	}
	return lowerDir
}

func FileArgs(dockerfilePathOrContent, ctxDir string) [2]string {
	if strings.Contains(dockerfilePathOrContent, "FROM ") {
		return [2]string{dockerfilePathOrContent, ctxDir}
	}
	return [2]string{dockerfilePathOrContent, ctxDir}
}

func Parse(dockerfilePathOrContent, ctxDir string) (*File, error) {
	content := dockerfilePathOrContent
	if !strings.Contains(dockerfilePathOrContent, "FROM ") {
		path := dockerfilePathOrContent
		if !filepath.IsAbs(path) {
			path = filepath.Join(ctxDir, path)
		}
		bs, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		content = string(bs)
	}
	return ParseString(content, ctxDir)
}

func ParseString(content, ctxDir string) (*File, error) {
	ctxDir, err := filepath.Abs(ctxDir)
	if err != nil {
		return nil, err
	}
	return parseString(content, ctxDir)
}

func ParseRecipeString(content string) (Recipe, error) {
	expanded, err := expandStage(content, "")
	if err != nil {
		return "", err
	}
	if _, err := parseString(expanded, "."); err != nil {
		return "", err
	}
	return Recipe(content), nil
}

func (r Recipe) Resolve(ctxDir string, stage string, args map[string]string) (*File, error) {
	ctxDir, err := filepath.Abs(ctxDir)
	if err != nil {
		return nil, err
	}
	content, err := expandStage(string(r), stage)
	if err != nil {
		return nil, err
	}
	missing := []string{}
	expanded := os.Expand(content, func(k string) string {
		if v, ok := args[k]; ok {
			return v
		}
		missing = append(missing, k)
		return ""
	})
	if len(missing) != 0 {
		return nil, fmt.Errorf("missing build args: %v", missing)
	}
	f, err := parseString(expanded, ctxDir)
	if err != nil {
		return nil, err
	}
	f.BaseID = hash(f.Base)
	parent := f.BaseID
	for i, c := range f.Layers {
		c.ID = ""
		switch c.K {
		case "COPY":
			c.ID = hash(parent, fmt.Sprint(c), copyHash(c, ctxDir))
		case "RUN":
			c.ID = hash(parent, fmt.Sprint(c))
		default:
			return nil, fmt.Errorf("unsupported cmd: %v", c)
		}
		f.Layers[i], parent = c, c.ID
	}
	return f, nil
}

func expandStage(content string, target string) (string, error) {
	lines := []string{}
	for l := range strings.SplitSeq(content, "\n") {
		lines = append(lines, strings.TrimSpace(l))
	}
	stages, last := map[string]string{}, ""
	for _, p := range strings.Split("\n"+strings.Join(lines, "\n"), "\nFROM ")[1:] {
		header, body, _ := strings.Cut(strings.TrimSpace(p), "\n")
		base, name, _ := strings.Cut(header, " AS ")
		switch parent, ok := stages[base]; {
		case strings.Contains(base, ":"):
			last = "FROM " + base
		case ok:
			last = parent
		default:
			return "", fmt.Errorf("unknown stage: %s", base)
		}
		if body = strings.TrimSpace(body); body != "" {
			last += "\n" + body
		}
		if name != "" {
			stages[name] = last
		}
	}
	if target == "" {
		return last, nil
	} else if v, ok := stages[target]; ok {
		return v, nil
	}
	return "", fmt.Errorf("unknown stage: %s", target)
}

func parseString(content, ctxDir string) (*File, error) {
	s, cs := bufio.NewScanner(strings.NewReader(content)), []CMD{}
	for v := ""; s.Scan(); {
		if l := strings.TrimSpace(s.Text()); l == "" || strings.HasPrefix(l, "#") {
			continue
		} else if l, ok := strings.CutSuffix(l, "\\"); ok {
			v += l + " "
		} else {
			ps := strings.SplitN(v+l, " ", 2)
			cs, v = append(cs, CMD{K: strings.ToUpper(ps[0]), V: ps[1]}), ""
		}
	}
	if err := s.Err(); err != nil {
		return nil, err
	} else if len(cs) == 0 || cs[0].K != "FROM" {
		return nil, fmt.Errorf("must start with FROM %v", cs)
	}
	base := strings.TrimSpace(strings.SplitN(cs[0].V, "#", 2)[0])
	d := &File{BaseID: hash(ctxDir, base), Base: base, CtxDir: cmp.Or(ctxDir, ".")}
	workDir, env, mnts := "/", []string{}, []string{}
	for i, c := range cs[1:] {
		switch c.K {
		case "CMD":
			d.CMD = CMD{K: "CMD", V: c.V}
		case "WORKDIR":
			workDir = c.V
		case "ENV":
			env = append(env, c.V)
		case "VOLUME":
			mnts = append(mnts, c.V)
		case "EXPOSE":
			d.Exposes = append(d.Exposes, c.V)
		case "LABEL":
			d.Labels = append(d.Labels, c.V)
		case "RUN", "COPY":
			c.ID = hash(d.CtxDir, d.Base, fmt.Sprint(i), fmt.Sprint(c))
			c.WorkDir, c.Env, c.Mounts = workDir, slices.Clone(env), slices.Clone(mnts)
			d.Layers = append(d.Layers, c)
		default:
			return nil, fmt.Errorf("unsupported cmd: %v", c)
		}
	}
	d.CMD.Env, d.CMD.Mounts, d.CMD.WorkDir = slices.Clone(env), slices.Clone(mnts), workDir
	return d, nil
}
