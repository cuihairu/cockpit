// Filesystem and archive verification layer (split out of main.go by responsibility): the unified
// source-tree/archive shape treeEntry, per-entry comparison diffEntries, and Zip Slip construction samples.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ---------- filesystem/archive layer ----------

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// treeEntry is the unified shape of an archive entry and a source-tree entry (kind: dir/reg/sym)
type treeEntry struct {
	Kind string
	Size int64
	SHA  string
	Link string
}

// buildTree walks the tree rooted at root; prefix is prepended to every relative key (the source tree passes a basename to
// align with the tar top-level dir, the restored tree passes an empty string -- after unpacking the relative keys are already in src/... form)
func buildTree(root, prefix string) (map[string]treeEntry, error) {
	out := make(map[string]treeEntry)
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			if prefix == "" {
				return nil // the restored tree's root directory itself is not keyed
			}
			out[prefix] = entryFor(info, p)
			return nil
		}
		key := rel
		if prefix != "" {
			key = prefix + "/" + rel
		}
		out[key] = entryFor(info, p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func entryFor(info os.FileInfo, p string) treeEntry {
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		link, _ := os.Readlink(p)
		return treeEntry{Kind: "sym", Link: link}
	case info.IsDir():
		return treeEntry{Kind: "dir"}
	case info.Mode().IsRegular():
		sha, _ := sha256File(p)
		return treeEntry{Kind: "reg", Size: info.Size(), SHA: sha}
	default:
		return treeEntry{Kind: "other"}
	}
}

// extractArchive parses tar.gz bytes into the unified shape (trailing slash stripped from keys)
func extractArchive(data []byte) (map[string]treeEntry, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("gzip: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	out := make(map[string]treeEntry)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("tar: %w", err)
		}
		key := strings.TrimSuffix(hdr.Name, "/")
		switch hdr.Typeflag {
		case tar.TypeDir:
			out[key] = treeEntry{Kind: "dir"}
		case tar.TypeSymlink:
			out[key] = treeEntry{Kind: "sym", Link: hdr.Linkname}
		case tar.TypeReg, tar.TypeRegA:
			h := sha256.New()
			size, err := io.Copy(h, tr)
			if err != nil {
				return nil, fmt.Errorf("entry %s: %w", hdr.Name, err)
			}
			out[key] = treeEntry{Kind: "reg", Size: size, SHA: hex.EncodeToString(h.Sum(nil))}
		default:
			out[key] = treeEntry{Kind: "other"}
		}
	}
	return out, nil
}

// diffEntries compares want/got key by key and returns the problem list (empty = identical)
func diffEntries(want, got map[string]treeEntry) []string {
	var probs []string
	for _, k := range sortedKeys(want) {
		w := want[k]
		g, ok := got[k]
		if !ok {
			probs = append(probs, "missing: "+k)
			continue
		}
		switch {
		case w.Kind != g.Kind:
			probs = append(probs, fmt.Sprintf("kind %s: want %s got %s", k, w.Kind, g.Kind))
		case w.Kind == "reg" && (w.SHA != g.SHA || w.Size != g.Size):
			probs = append(probs, fmt.Sprintf("content %s: want sha=%s/%d got sha=%s/%d", k, w.SHA, w.Size, g.SHA, g.Size))
		case w.Kind == "sym" && w.Link != g.Link:
			probs = append(probs, fmt.Sprintf("link %s: want %q got %q", k, w.Link, g.Link))
		}
	}
	for _, k := range sortedKeys(got) {
		if _, ok := want[k]; !ok {
			probs = append(probs, "extra: "+k)
		}
	}
	return probs
}

func sortedKeys(m map[string]treeEntry) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// evilEscapeEntries are the escaping entries of the Zip Slip construction sample (escaping relative to destDir)
var evilEscapeEntries = []string{"../zipslip-escape-1", "sub/../../zipslip-escape-2"}

const evilOKEntry = "ok.txt"

// writeEvilTar builds a malicious archive: 1 normal entry + 2 escaping entries
func writeEvilTar(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	write := func(name, content string) error {
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write([]byte(content))
		return err
	}
	for _, e := range evilEscapeEntries {
		if err := write(e, "pwned"); err != nil {
			f.Close()
			return err
		}
	}
	if err := write(evilOKEntry, "safe-content"); err != nil {
		f.Close()
		return err
	}
	if err := tw.Close(); err != nil {
		f.Close()
		return err
	}
	if err := gz.Close(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// escapeTarget is where a malicious entry would land if not intercepted (same form as unpack's Join+Clean)
func escapeTarget(destDir, name string) string {
	return filepath.Clean(filepath.Join(destDir, name))
}
