// Command mkmirror turns provider release zips into a Terraform provider
// mirror directory for registry.terraform.io/rcobb2/hyperv.
//
// The output directory is valid as both:
//   - a filesystem mirror (packed layout: the zips under HOST/NAMESPACE/TYPE/),
//     for provider_installation { filesystem_mirror { path = OUT } };
//   - a network mirror (index.json and <version>.json next to the zips), for
//     provider_installation { network_mirror { url = "https://…/" } } once OUT
//     is served over HTTPS.
//
// Re-running with another version adds it; existing versions are kept, and a
// version whose archives changed is rewritten.
//
//	mkmirror -dist dist -out mirror
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
)

const (
	hostname  = "registry.terraform.io"
	namespace = "rcobb2"
	ptype     = "hyperv"
)

// terraform-provider-hyperv_<version>_<os>_<arch>.zip (GoReleaser archive name).
var archiveRE = regexp.MustCompile(`^terraform-provider-` + ptype + `_(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)_([a-z0-9]+)_([a-z0-9]+)\.zip$`)

type archive struct {
	URL    string   `json:"url"`
	Hashes []string `json:"hashes"`
}

type versionDoc struct {
	Archives map[string]archive `json:"archives"`
}

type indexDoc struct {
	Versions map[string]struct{} `json:"versions"`
}

func main() {
	dist := flag.String("dist", "dist", "directory holding the release zips")
	out := flag.String("out", "mirror", "mirror root to create or update")
	flag.Parse()
	if err := run(*dist, *out); err != nil {
		fmt.Fprintln(os.Stderr, "mkmirror:", err)
		os.Exit(1)
	}
}

func run(dist, out string) error {
	entries, err := os.ReadDir(dist)
	if err != nil {
		return err
	}
	dir := filepath.Join(out, hostname, namespace, ptype)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	found := map[string]map[string]archive{} // version -> os_arch -> archive
	for _, e := range entries {
		m := archiveRE.FindStringSubmatch(e.Name())
		if e.IsDir() || m == nil {
			continue
		}
		version, target := m[1], m[2]+"_"+m[3]
		sum, err := copyAndHash(filepath.Join(dist, e.Name()), filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		if found[version] == nil {
			found[version] = map[string]archive{}
		}
		// zh: is the hash of the zip itself, which is what a mirror can vouch for.
		found[version][target] = archive{URL: e.Name(), Hashes: []string{"zh:" + sum}}
	}
	if len(found) == 0 {
		return fmt.Errorf("no terraform-provider-%s_<version>_<os>_<arch>.zip in %s", ptype, dist)
	}

	idx := indexDoc{Versions: map[string]struct{}{}}
	if err := readJSON(filepath.Join(dir, "index.json"), &idx); err != nil && !os.IsNotExist(err) {
		return err
	}
	if idx.Versions == nil {
		idx.Versions = map[string]struct{}{}
	}
	versions := make([]string, 0, len(found))
	for v := range found {
		versions = append(versions, v)
	}
	sort.Strings(versions)
	for _, v := range versions {
		if err := writeJSON(filepath.Join(dir, v+".json"), versionDoc{Archives: found[v]}); err != nil {
			return err
		}
		idx.Versions[v] = struct{}{}
		fmt.Printf("%s/%s/%s %s: %d platform(s)\n", hostname, namespace, ptype, v, len(found[v]))
	}
	return writeJSON(filepath.Join(dir, "index.json"), idx)
}

func copyAndHash(src, dst string) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	outF, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(outF, h), in); err != nil {
		outF.Close()
		return "", err
	}
	if err := outF.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), os.Rename(tmp, dst)
}

func readJSON(path string, v interface{}) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(path string, v interface{}) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
