package desktop

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

type nativePlugin struct {
	File, ID, Name, Version string
	Requires                map[string]string
	Conflicts               []string
}
type nativePackage struct {
	Key, Label string
	Plugins    []nativePlugin
	Files      map[string]string
	Base       bool
}
type nativeProfile struct {
	Root, Name         string
	SourceID, Instance string
	Mods               []templateMod
	Recovered          []string
	Created            int64
	Keys               []string
}
type nativeCatalog struct {
	Packages []nativePackage
	Profiles []nativeProfile
}
type nativeFiles map[string][]byte

func nativeVersion(s string) ([4]int, bool) {
	var v [4]int
	parts := strings.Split(s, ".")
	if len(parts) > 4 {
		return v, false
	}
	for i, p := range parts {
		n, e := strconv.Atoi(p)
		if e != nil || n < 0 {
			return v, false
		}
		v[i] = n
	}
	return v, true
}
func nativeSatisfies(v, min string) bool {
	if min == "" {
		return true
	}
	a, x := nativeVersion(v)
	b, y := nativeVersion(min)
	return x && y && slices.Compare(a[:], b[:]) >= 0
}

// Resolve a closure before writing any runtime files. Explicit choices take
// precedence. Do not guess between different builds of the same version.
func resolveNative(c nativeCatalog, keys []string) ([]nativePackage, error) {
	index := map[string]nativePackage{}
	for _, p := range c.Packages {
		index[p.Key] = p
	}
	var plan []nativePackage
	enabled := map[string]bool{}
	providers := map[string]nativePlugin{}
	dlls := map[string]string{}
	add := func(p nativePackage) error {
		if enabled[p.Key] {
			return nil
		}
		if p.Key == "" {
			return errors.New("A selected package is missing from the library")
		}
		for _, m := range p.Plugins {
			id := strings.ToLower(m.ID)
			if prior, ok := providers[id]; ok {
				return fmt.Errorf("Select one version of %s (%s and %s selected)", m.Name, prior.Version, m.Version)
			}
			providers[id] = m
		}
		for f, h := range p.Files {
			if !strings.HasPrefix(f, "plugins/") || !strings.HasSuffix(strings.ToLower(f), ".dll") {
				continue
			}
			id := modpackID(path.Base(f))
			if id == "" {
				return fmt.Errorf("Unsupported plugin filename %s", path.Base(f))
			}
			if dlls[id] != "" && dlls[id] != h {
				return fmt.Errorf("Conflicting builds of %s.dll", id)
			}
			dlls[id] = h
		}
		enabled[p.Key] = true
		plan = append(plan, p)
		return nil
	}
	for _, key := range keys {
		if err := add(index[key]); err != nil {
			return nil, err
		}
	}
	for i := 0; i < len(plan); i++ {
		for _, m := range plan[i].Plugins {
			for dep, min := range m.Requires {
				id := strings.ToLower(dep)
				if found, ok := providers[id]; ok {
					if !nativeSatisfies(found.Version, min) {
						return nil, fmt.Errorf("%s requires %s %s or later; selected %s", m.Name, dep, min, found.Version)
					}
					continue
				}
				var best nativePackage
				var version [4]int
				tied := false
				for _, p := range c.Packages {
					for _, candidate := range p.Plugins {
						if !strings.EqualFold(candidate.ID, dep) || !nativeSatisfies(candidate.Version, min) {
							continue
						}
						n, _ := nativeVersion(candidate.Version)
						if best.Key == "" || slices.Compare(n[:], version[:]) > 0 {
							best, version, tied = p, n, false
						} else if n == version && best.Key != p.Key {
							tied = true
						}
					}
				}
				if tied {
					return nil, fmt.Errorf("Select a specific build of %s for %s", dep, m.Name)
				}
				if best.Key == "" {
					return nil, fmt.Errorf("%s requires %s. Import its package first", m.Name, strings.TrimSpace(dep+" "+min))
				}
				if err := add(best); err != nil {
					return nil, err
				}
			}
		}
	}
	for _, p := range plan {
		for _, m := range p.Plugins {
			for _, id := range m.Conflicts {
				if other, ok := providers[strings.ToLower(id)]; ok {
					return nil, fmt.Errorf("%s conflicts with %s", m.Name, other.Name)
				}
			}
		}
	}
	return plan, nil
}

func nativeWrite(root *os.Root, name string, data []byte) error {
	if !validLocalArchivePath(name) {
		return fmt.Errorf("Unsupported member %s", name)
	}
	if err := root.MkdirAll(path.Dir(name), 0700); err != nil {
		return err
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}
func nativeReadMetadata(ctx context.Context, tools string, names []string) ([]nativePlugin, error) {
	if len(names) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(tools, "PlayerSync.Metadata.exe"))
	cmd.Dir = tools
	hideTemplateReader(cmd)
	cmd.Stdin = strings.NewReader(strings.Join(names, "\n") + "\n")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("Could not read BepInEx metadata for %s. Check the PlayerSync metadata tools", filepath.Base(names[0]))
	}
	var plugins []nativePlugin
	if len(out) > 1<<20 || json.Unmarshal(out, &plugins) != nil {
		return nil, errors.New("Invalid BepInEx metadata")
	}
	return plugins, nil
}
func nativeKey(files map[string]string) string {
	b, _ := json.Marshal(files)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
func nativeStore(ctx context.Context, home, tools, label string, base bool, files nativeFiles) (nativePackage, error) {
	p := nativePackage{Label: label, Base: base, Files: map[string]string{}}
	for n, b := range files {
		p.Files[n] = syncDigest(b)
	}
	p.Key = nativeKey(p.Files)
	dst := filepath.Join(home, "packages", p.Key)
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return p, err
	}
	if b, e := os.ReadFile(filepath.Join(dst, "package.json")); e == nil {
		var existing nativePackage
		if json.Unmarshal(b, &existing) != nil || existing.Key != p.Key {
			return p, errors.New("Invalid cached template")
		}
		if _, e = nativeVerify(dst, existing); e != nil {
			return p, e
		}
		return existing, nil
	}
	temp, err := os.MkdirTemp(home, "import-")
	if err != nil {
		return p, err
	}
	defer os.RemoveAll(temp)
	d, err := os.OpenRoot(temp)
	if err != nil {
		return p, err
	}
	defer d.Close()
	var assemblies []string
	for name, data := range files {
		if err := nativeWrite(d, name, data); err != nil {
			return p, err
		}
		if strings.HasPrefix(name, "plugins/") && strings.HasSuffix(strings.ToLower(name), ".dll") {
			if !managedLocalDLL(data) {
				return p, fmt.Errorf("Not a managed plugin: %s", name)
			}
			assemblies = append(assemblies, filepath.Join(temp, name))
		}
	}
	sort.Strings(assemblies)
	p.Plugins, err = nativeReadMetadata(ctx, tools, assemblies)
	if err != nil {
		return p, err
	}
	if len(p.Plugins) > 0 {
		p.Label = p.Plugins[0].Name + " " + p.Plugins[0].Version
	}
	if !base && len(p.Plugins) == 0 && len(assemblies) == 0 {
		return p, errors.New("Package contains no DLL")
	}
	meta, err := json.Marshal(p)
	if err != nil {
		return p, err
	}
	if err := nativeWrite(d, "package.json", meta); err != nil {
		return p, err
	}
	d.Close()
	if _, e := os.Lstat(dst); e == nil {
		if _, e = nativeVerify(dst, p); e != nil {
			return p, e
		}
		return p, nil
	}
	return p, publishNative(temp, dst)
}
func nativeVerify(dir string, p nativePackage) (nativeFiles, error) {
	if nativeKey(p.Files) != p.Key {
		return nil, errors.New("Package index changed")
	}
	d, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	out := nativeFiles{}
	var total int64
	for name, h := range p.Files {
		if !validLocalArchivePath(name) {
			return nil, errors.New("Invalid package path")
		}
		raw, e := sessionSourceFile(context.Background(), d, nil, name, (256<<20)-total)
		if e != nil || syncDigest(raw) != h {
			return nil, fmt.Errorf("Reimport %s. File verification failed for %s", p.Label, name)
		}
		total += int64(len(raw))
		out[name] = raw
	}
	return out, nil
}
func nativeList(home string) (nativeCatalog, error) {
	c := nativeCatalog{Packages: []nativePackage{}, Profiles: []nativeProfile{}}
	for _, kind := range []string{"packages", "profiles"} {
		list, err := os.ReadDir(filepath.Join(home, kind))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return c, err
		}
		for _, item := range list {
			if !item.IsDir() || strings.HasPrefix(item.Name(), ".") {
				continue
			}
			dir := filepath.Join(home, kind, item.Name())
			if kind == "packages" {
				var p nativePackage
				b, e := os.ReadFile(filepath.Join(dir, "package.json"))
				if e != nil || json.Unmarshal(b, &p) != nil || p.Key != item.Name() || p.Key != nativeKey(p.Files) {
					return c, errors.New("Corrupt library record")
				}
				c.Packages = append(c.Packages, p)
			} else {
				var p nativeProfile
				b, e := os.ReadFile(filepath.Join(dir, "profile.json"))
				if e != nil || json.Unmarshal(b, &p) != nil {
					continue
				}
				p.Root = filepath.Join(dir, "BepInEx")
				c.Profiles = append(c.Profiles, p)
			}
		}
	}
	sort.Slice(c.Packages, func(i, j int) bool { return c.Packages[i].Label < c.Packages[j].Label })
	return c, nil
}

func publishNative(temp, dst string) error {
	var err error
	for n := 0; n < 10; n++ {
		if _, e := os.Lstat(dst); !errors.Is(e, os.ErrNotExist) {
			return errors.New("Library destination already exists")
		}
		err = os.Rename(temp, dst)
		if !errors.Is(err, fs.ErrPermission) {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}
