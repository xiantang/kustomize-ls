package crd

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// maxFiles bounds the files one pattern may expand to.
const maxFiles = 10_000

// maxFileSize skips files too large to be worth parsing.
const maxFileSize = 8 << 20

// Expand turns configured CRD paths into files. Relative patterns are
// interpreted against base. A pattern may name a file, a directory (all
// .yaml, .yml and .json files below it), or a glob where `*` and `?` match
// within a path segment and `**` matches any number of segments. Hidden
// directories are not searched unless the pattern names them.
func Expand(ctx context.Context, base string, patterns []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = filepath.Clean(p)
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, pat := range patterns {
		if ctx.Err() != nil {
			return nil
		}
		pat = strings.TrimSpace(pat)
		if pat == "" {
			continue
		}
		if strings.HasPrefix(pat, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				pat = filepath.Join(home, pat[2:])
			}
		}
		if !filepath.IsAbs(pat) {
			if base == "" {
				continue
			}
			pat = filepath.Join(base, pat)
		}
		if !strings.ContainsAny(pat, "*?[") {
			fi, err := os.Stat(pat)
			switch {
			case err != nil:
			case fi.IsDir():
				for _, f := range walkYAML(ctx, pat, nil) {
					add(f)
				}
			default:
				add(pat)
			}
			continue
		}
		dir, re := globRoot(pat)
		for _, f := range walkYAML(ctx, dir, re) {
			add(f)
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return out
}

// globRoot splits a glob into the directory before its first wildcard and
// a regular expression matching full slash paths.
func globRoot(pat string) (string, *regexp.Regexp) {
	slash := filepath.ToSlash(pat)
	i := strings.IndexAny(slash, "*?[")
	dir := slash[:strings.LastIndexByte(slash[:i], '/')+1]
	var b strings.Builder
	b.WriteString("^")
	for j := 0; j < len(slash); j++ {
		c := slash[j]
		switch {
		case strings.HasPrefix(slash[j:], "**/"):
			b.WriteString("(?:.*/)?")
			j += 2
		case strings.HasPrefix(slash[j:], "**"):
			b.WriteString(".*")
			j++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '[':
			if k := strings.IndexByte(slash[j:], ']'); k > 0 {
				class := slash[j+1 : j+k]
				if strings.HasPrefix(class, "!") {
					class = "^" + class[1:]
				}
				b.WriteString("[" + class + "]")
				j += k
			} else {
				b.WriteString(`\[`)
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		re = regexp.MustCompile(`^$`)
	}
	return filepath.FromSlash(dir), re
}

// walkYAML lists YAML and JSON files under dir whose slash path matches re
// (all when re is nil), bounded by maxFiles.
func walkYAML(ctx context.Context, dir string, re *regexp.Regexp) []string {
	return walkYAMLWith(ctx, dir, re, filepath.WalkDir)
}

func walkYAMLWith(ctx context.Context, dir string, re *regexp.Regexp, walkDir func(string, fs.WalkDirFunc) error) []string {
	var out []string
	_ = walkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return fs.SkipAll
		}
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if p != dir && (strings.HasPrefix(name, ".") || name == "node_modules") {
				return fs.SkipDir
			}
			return nil
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".yaml", ".yml", ".json":
		default:
			return nil
		}
		if re != nil && !re.MatchString(filepath.ToSlash(p)) {
			return nil
		}
		out = append(out, filepath.Clean(p))
		if len(out) >= maxFiles {
			return fs.SkipAll
		}
		return nil
	})
	if ctx.Err() != nil {
		return nil
	}
	sort.Strings(out)
	return out
}

// Buffers gives access to open editor buffers, which take priority over
// files on disk.
type Buffers interface {
	ReadFile(path string) ([]byte, error)
	IsOpen(path string) bool
}

// Cache keeps the definitions parsed from each file while the file's size
// and modification time are unchanged. Open buffers are parsed every time.
// It is safe for concurrent use.
type Cache struct {
	mu      sync.Mutex
	entries map[string]cacheEntry
}

type cacheEntry struct {
	size    int64
	modTime time.Time
	defs    []*Definition
}

// NewCache returns an empty cache.
func NewCache() *Cache { return &Cache{entries: map[string]cacheEntry{}} }

// Registry loads the definitions from files, in order, and indexes them.
func (c *Cache) Registry(ctx context.Context, files []string, bufs Buffers) *Registry {
	var defs []*Definition
	for _, f := range files {
		if ctx.Err() != nil {
			return nil
		}
		defs = append(defs, c.load(ctx, f, bufs)...)
	}
	if ctx.Err() != nil {
		return nil
	}
	return NewRegistry(defs)
}

func (c *Cache) load(ctx context.Context, path string, bufs Buffers) []*Definition {
	if bufs != nil && bufs.IsOpen(path) {
		content, err := bufs.ReadFile(path)
		if err != nil {
			return nil
		}
		return parse(ctx, path, content)
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxFileSize {
		return nil
	}
	c.mu.Lock()
	e, ok := c.entries[path]
	c.mu.Unlock()
	if ok && e.size == fi.Size() && e.modTime.Equal(fi.ModTime()) {
		return e.defs
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	defs := parse(ctx, path, content)
	if ctx.Err() != nil {
		return nil // A canceled parse must never replace cached definitions.
	}
	c.mu.Lock()
	c.entries[path] = cacheEntry{size: fi.Size(), modTime: fi.ModTime(), defs: defs}
	c.mu.Unlock()
	return defs
}
